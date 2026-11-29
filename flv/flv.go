/*
Package flv reads the tracks and samples of a Flash Video file, including the
codecs of Enhanced RTMP (HEVC, AV1, VP9, Opus, FLAC, AC-3 and others) and its
multitrack and timestamp extensions.

[Open] indexes every tag of a file without reading its media data. A sequence
header becomes one of its track's [Track.Configs] instead of a sample.

	f, err := flv.Open(r, size)
	if err != nil {
		return err
	}

	for s, err := range f.Video().Samples() {
		if err != nil {
			return err
		}

		_ = s.Data
	}

# Errors

[ErrInvalid] means the file is malformed, [ErrUnsupported] that it uses
encrypted tags or changes a track's codec.
*/
package flv

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"time"
)

var (
	ErrInvalid     = errors.New("flv: invalid file")
	ErrUnsupported = errors.New("flv: unsupported feature")
)

func errInvalidf(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

func errUnsupportedf(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnsupported}, a...)...)
}

// Tag types.
const (
	TagAudio  = 8
	TagVideo  = 9
	TagScript = 18
)

// Video codec IDs of a tag that is not enhanced. VideoHEVC is an extension outside the specification.
const (
	VideoH263     = 2
	VideoScreen   = 3
	VideoVP6      = 4
	VideoVP6Alpha = 5
	VideoScreen2  = 6
	VideoAVC      = 7
	VideoHEVC     = 12
)

// Sound formats of an audio tag.
const (
	SoundPCM           = 0
	SoundADPCM         = 1
	SoundMP3           = 2
	SoundPCMLE         = 3
	SoundNellymoser16k = 4
	SoundNellymoser8k  = 5
	SoundNellymoser    = 6
	SoundALaw          = 7
	SoundMuLaw         = 8
	SoundEx            = 9
	SoundAAC           = 10
	SoundSpeex         = 11
	SoundMP38k         = 14
	SoundDevice        = 15
)

// File is an opened FLV file.
type File struct {
	// Version is the header's file version, 1 for every file in use.
	Version int

	// Duration is the onMetaData duration, else the latest time of a tag or sample.
	Duration time.Duration

	// Metadata is the onMetaData object, nil when the file has none.
	Metadata map[string]any

	// Tracks are in the order their first tag appears.
	Tracks []*Track

	r io.ReaderAt
}

// Track is one audio or video track of a file and the index of its samples.
type Track struct {
	// Type is TagAudio or TagVideo.
	Type int

	// ID is the Enhanced RTMP multitrack ID, 0 for a track outside a multitrack tag.
	ID int

	// CodecID is the video codec ID or the sound format of a tag that is not enhanced.
	CodecID int

	// FourCC is the codec of an enhanced track, empty otherwise.
	FourCC string

	// Configs are the distinct sequence headers in order, such as an avcC record or an AudioSpecificConfig.
	Configs [][]byte

	// SampleRate, Channels and SampleBits are from the first audio tag; AAC and enhanced tracks carry theirs in Configs.
	SampleRate, Channels, SampleBits int

	// Width and Height are the onMetaData size, set on the first video track.
	Width, Height int

	samples []sample
	cur     int
	file    *File
}

// Sample is one sample of a track.
type Sample struct {
	// Data is the codec's packet, nil from Info.
	Data []byte

	// DTS and PTS are the decoding and presentation times.
	DTS, PTS time.Duration

	// Key reports a key frame; every audio sample is one.
	Key bool

	// Config indexes Track.Configs, -1 before the first sequence header.
	Config int

	// Offset and Size locate Data in the file.
	Offset int64
	Size   int
}

type sample struct {
	off    int64
	size   uint32
	dts    time.Duration
	cts    time.Duration
	config int32
	key    bool
}

// Video is the first video track, or nil.
func (f *File) Video() *Track {
	return f.first(TagVideo)
}

// Audio is the first audio track, or nil.
func (f *File) Audio() *Track {
	return f.first(TagAudio)
}

func (f *File) first(typ int) *Track {
	for _, t := range f.Tracks {
		if t.Type == typ {
			return t
		}
	}

	return nil
}

// Len is the number of samples in the track, 0 for a nil track.
func (t *Track) Len() int {
	if t == nil {
		return 0
	}

	return len(t.samples)
}

// Info is sample i without its data. It panics unless 0 <= i < Len.
func (t *Track) Info(i int) Sample {
	s := &t.samples[i]

	return Sample{
		DTS:    s.dts,
		PTS:    s.dts + s.cts,
		Key:    s.key,
		Config: int(s.config),
		Offset: s.off,
		Size:   int(s.size),
	}
}

// ReadSample is sample i, its data read into buf when buf is large enough.
func (t *Track) ReadSample(i int, buf []byte) (Sample, error) {
	if i < 0 || i >= t.Len() {
		return Sample{}, fmt.Errorf("flv: sample %d of %d", i, t.Len())
	}

	s := t.Info(i)

	if cap(buf) < s.Size {
		buf = make([]byte, s.Size)
	}

	s.Data = buf[:s.Size]

	if _, err := t.file.r.ReadAt(s.Data, s.Offset); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}

		return Sample{}, err
	}

	return s, nil
}

// Sample is sample i with its data.
func (t *Track) Sample(i int) (Sample, error) {
	return t.ReadSample(i, nil)
}

// Samples yields every sample of the track in order.
func (t *Track) Samples() iter.Seq2[Sample, error] {
	return func(yield func(Sample, error) bool) {
		for i := range t.Len() {
			s, err := t.Sample(i)
			if !yield(s, err) || err != nil {
				return
			}
		}
	}
}

// SampleTime is the presentation time of sample i and whether it is a key frame.
func (t *Track) SampleTime(i int) (time.Duration, bool) {
	s := &t.samples[i]

	return s.dts + s.cts, s.key
}

// SampleData is the data of sample i, read into buf when it fits, and its sequence header.
func (t *Track) SampleData(i int, buf []byte) (data, config []byte, err error) {
	s, err := t.ReadSample(i, buf)
	if err != nil {
		return nil, nil, err
	}

	if s.Config >= 0 {
		config = t.Configs[s.Config]
	}

	return s.Data, config, nil
}
