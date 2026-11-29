/*
Package mkv reads the tracks and frames of a Matroska or WebM file.

	f, err := mkv.Open(r, size)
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
compressed or encrypted frames.
*/
package mkv

import (
	"errors"
	"fmt"
	"iter"
	"time"
)

var (
	ErrInvalid     = errors.New("mkv: invalid file")
	ErrUnsupported = errors.New("mkv: unsupported feature")
)

func errInvalidf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

func errUnsupportedf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, fmt.Sprintf(format, a...))
}

const (
	maxHeader = 16 << 20
	maxFrames = 1 << 23
)

// File is an opened Matroska or WebM file.
type File struct {
	// DocType is "matroska" or "webm".
	DocType string

	// Duration is the segment duration, 0 when the file does not say.
	Duration time.Duration

	Tracks []*Track

	src   source
	scale int64
	byNum map[uint64]*Track
	count int
}

// Track is one track of a file and the index of its frames.
type Track struct {
	Number uint64

	// Type is 1 for video, 2 for audio and 17 for subtitles, as in the Matroska specification.
	Type int

	// Codec is the codec ID, such as "V_MPEG4/ISO/AVC" or "V_VP8".
	Codec string

	// CodecPrivate is the codec's configuration, an avcC record for AVC.
	CodecPrivate []byte

	// Width and Height are the coded size of a video track.
	Width, Height int

	// DisplayWidth and DisplayHeight are the display size of a video track, 0 when unspecified.
	DisplayWidth, DisplayHeight int

	// Language is the track's language, "eng" when the file does not say.
	Language string

	// DefaultDuration is the duration of a frame, 0 when unspecified.
	DefaultDuration time.Duration

	// CodecDelay is the decoder's delay, already taken off every PTS.
	CodecDelay time.Duration

	frames []frame
	prefix []byte
	file   *File
}

// Sample is one frame of a track.
type Sample struct {
	// Data is nil when the frame was looked up by [Track.Info].
	Data []byte

	PTS time.Duration

	// Key reports a frame from which decoding can start.
	Key bool

	// Offset and Size locate the frame in the file.
	Offset int64
	Size   int
}

type frame struct {
	off  int64
	size uint32
	key  bool
	pts  int64
}

// Video is the first video track, or nil.
func (f *File) Video() *Track {
	return f.first(1)
}

// Audio is the first audio track, or nil.
func (f *File) Audio() *Track {
	return f.first(2)
}

func (f *File) first(typ int) *Track {
	for _, t := range f.Tracks {
		if t.Type == typ {
			return t
		}
	}

	return nil
}

// Track is the track with the given number, or nil.
func (f *File) Track(number uint64) *Track {
	return f.byNum[number]
}

// Len is the number of frames in the track, 0 for a nil track.
func (t *Track) Len() int {
	if t == nil {
		return 0
	}

	return len(t.frames)
}

// Info is frame i without its data. It panics unless 0 <= i < Len.
func (t *Track) Info(i int) Sample {
	fr := &t.frames[i]

	return Sample{
		PTS:    time.Duration(fr.pts),
		Key:    fr.key,
		Offset: fr.off,
		Size:   len(t.prefix) + int(fr.size),
	}
}

// ReadSample is frame i, its data read into buf when buf is large enough.
func (t *Track) ReadSample(i int, buf []byte) (Sample, error) {
	if i < 0 || i >= len(t.frames) {
		return Sample{}, fmt.Errorf("mkv: frame %d of %d", i, len(t.frames))
	}

	s := t.Info(i)

	if cap(buf) < s.Size {
		buf = make([]byte, s.Size)
	}

	s.Data = buf[:s.Size]
	copy(s.Data, t.prefix)

	if err := t.file.src.read(s.Data[len(t.prefix):], s.Offset); err != nil {
		return Sample{}, err
	}

	return s, nil
}

// Sample is frame i with its data.
func (t *Track) Sample(i int) (Sample, error) {
	return t.ReadSample(i, nil)
}

// Samples yields every frame of the track in order.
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

// SampleTime is the presentation time of frame i and whether it is a key frame.
func (t *Track) SampleTime(i int) (time.Duration, bool) {
	fr := &t.frames[i]

	return time.Duration(fr.pts), fr.key
}

// SampleData is the data of frame i, read into buf when it fits, and the track's CodecPrivate.
func (t *Track) SampleData(i int, buf []byte) (data, config []byte, err error) {
	s, err := t.ReadSample(i, buf)
	if err != nil {
		return nil, nil, err
	}

	return s.Data, t.CodecPrivate, nil
}
