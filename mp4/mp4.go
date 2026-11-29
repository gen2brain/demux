/*
Package mp4 reads the tracks and samples of an ISO base media file (MP4, M4V,
MOV).

[Open] indexes a file without reading its media data. Every track is listed,
whatever its codec, and a fragmented file is indexed the same way as one whose
samples are all described in its movie box, so a caller never sees the
difference.

	f, err := mp4.Open(r, size)
	if err != nil {
		return err
	}

	for s, err := range f.Video().Samples() {
		if err != nil {
			return err
		}

		_ = s.Data
	}

# Timing

A [Sample] carries its decoding and presentation times in the track's
timescale. Both are shifted by the first media edit of the track's edit list,
as players do, so the first picture shown is at zero; [Track.Edits] holds the
whole list for a caller that wants more of it. [Track.Time] converts a tick
count to a duration.

# Errors

[ErrInvalid] means the file is malformed. [ErrUnsupported] means it is valid
and uses something this package does not read: media data held in another
file, an encrypted sample entry, or more samples than a track may index.
*/
package mp4

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"math"
	"math/bits"
	"time"
)

var (
	ErrInvalid     = errors.New("mp4: invalid file")
	ErrUnsupported = errors.New("mp4: unsupported feature")
)

func errInvalidf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

func errUnsupportedf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, fmt.Sprintf(format, a...))
}

const (
	maxMoov    = 1 << 30
	maxMoof    = 64 << 20
	maxSamples = 1 << 23
)

// File is an opened ISO base media file.
type File struct {
	// MajorBrand and Brands are from the file type box, empty when there is
	// none.
	MajorBrand string
	Brands     []string

	// Timescale is the movie's, which edit list durations are counted in.
	Timescale uint32

	Tracks []*Track

	src    source
	byID   map[uint32]*Track
	budget int
}

// Track is one track of a file and the index of its samples.
type Track struct {
	ID uint32

	// Handler is the handler type, "vide" for video and "soun" for audio.
	Handler string

	// Codec is the four-character code of the first sample entry.
	Codec string

	// Timescale is the number of ticks a second of this track counts.
	Timescale uint32

	// Width and Height are the coded size of a visual track's first sample
	// entry.
	Width, Height int

	// Language is the ISO 639-2/T code of the track's media.
	Language string

	Entries []SampleEntry
	Edits   []Edit

	samples []sample
	shift   int64
	file    *File
}

// SampleEntry is one sample description of a track.
type SampleEntry struct {
	// Codec is the entry's four-character code.
	Codec string

	// ConfigType names the codec configuration box, such as "avcC" or "esds",
	// and Config is its payload.
	ConfigType string
	Config     []byte

	// Width and Height are set for a visual entry.
	Width, Height int

	// Channels and SampleRate are set for an audio entry.
	Channels, SampleRate int

	external  bool
	encrypted bool
}

// Edit is one entry of a track's edit list.
type Edit struct {
	// Duration is in the movie's timescale.
	Duration uint64

	// MediaTime is the edit's start in the track's timescale; -1 marks an
	// empty edit.
	MediaTime int64

	// Rate is the media rate in 16.16 fixed point.
	Rate int32
}

// Sample is one sample of a track.
type Sample struct {
	// Data is nil when the sample was looked up by [Track.Info].
	Data []byte

	// DTS and PTS are in the track's timescale.
	DTS, PTS int64

	Duration uint32

	// Key reports a sync sample, from which decoding can start.
	Key bool

	// Entry indexes [Track.Entries].
	Entry int

	// Offset and Size locate the sample in the file.
	Offset int64
	Size   int
}

type extent struct {
	start, off, n uint64
}

type sample struct {
	off   uint64
	size  uint32
	dur   uint32
	dts   int64
	cto   int32
	entry uint16
	key   bool
}

// Open indexes the file r of size bytes.
func Open(r io.ReaderAt, size int64) (*File, error) {
	if size < 0 {
		return nil, ErrInvalid
	}

	f := &File{src: source{r: r, size: uint64(size)}, byID: map[uint32]*Track{}, budget: maxSamples}

	var (
		moov  []byte
		moofs []extent
	)

	err := f.src.eachBox(func(typ string, start, off, n uint64) error {
		switch typ {
		case "ftyp":
			b, err := f.src.at(off, min(n, 1024))
			if err != nil {
				return err
			}

			f.parseFtyp(b)
		case "moov":
			if moov != nil {
				return errInvalidf("a second movie box")
			}

			if n > maxMoov {
				return errUnsupportedf("a movie box of %d bytes", n)
			}

			b, err := f.src.at(off, n)
			if err != nil {
				return err
			}

			moov = b
		case "moof":
			moofs = append(moofs, extent{start, off, n})
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	if moov == nil {
		return nil, errInvalidf("no movie box")
	}

	defaults, err := f.parseMoov(moov)
	if err != nil {
		return nil, err
	}

	for _, m := range moofs {
		if err := f.parseMoof(m, defaults); err != nil {
			return nil, err
		}
	}

	for _, t := range f.Tracks {
		if err := t.finish(); err != nil {
			return nil, err
		}
	}

	return f, nil
}

func (f *File) parseFtyp(b []byte) {
	r := &reader{b: b}

	f.MajorBrand = r.str4()
	r.skip(4)

	for r.remaining() >= 4 {
		f.Brands = append(f.Brands, r.str4())
	}
}

// Video is the first video track, or nil.
func (f *File) Video() *Track {
	return f.first("vide")
}

// Audio is the first audio track, or nil.
func (f *File) Audio() *Track {
	return f.first("soun")
}

func (f *File) first(handler string) *Track {
	for _, t := range f.Tracks {
		if t.Handler == handler && len(t.Entries) > 0 {
			return t
		}
	}

	return nil
}

// Track is the track with the given ID, or nil.
func (f *File) Track(id uint32) *Track {
	return f.byID[id]
}

func (f *File) take(t *Track, n int) error {
	if n < 0 || n > f.budget {
		return errUnsupportedf("track %d would bring the file past %d samples", t.ID, maxSamples)
	}

	f.budget -= n

	return nil
}

func (f *File) fits(n int, size uint32) bool {
	hi, lo := bits.Mul64(uint64(n), uint64(max(size, 1)))

	return hi == 0 && lo <= f.src.size
}

// Len is the number of samples in the track, 0 for a nil track.
func (t *Track) Len() int {
	if t == nil {
		return 0
	}

	return len(t.samples)
}

// SampleTime is the presentation time of sample i and whether it is a sync sample.
func (t *Track) SampleTime(i int) (time.Duration, bool) {
	s := t.Info(i)

	return t.Time(s.PTS), s.Key
}

// SampleData is the data of sample i, read into buf when it fits, and its entry's configuration.
func (t *Track) SampleData(i int, buf []byte) (data, config []byte, err error) {
	s, err := t.ReadSample(i, buf)
	if err != nil {
		return nil, nil, err
	}

	return s.Data, t.Entries[s.Entry].Config, nil
}

// Info is sample i without its data. It panics unless 0 <= i < Len.
func (t *Track) Info(i int) Sample {
	s := &t.samples[i]

	return Sample{
		DTS:      s.dts + t.shift,
		PTS:      s.dts + int64(s.cto) + t.shift,
		Duration: s.dur,
		Key:      s.key,
		Entry:    int(s.entry),
		Offset:   int64(s.off),
		Size:     int(s.size),
	}
}

// ReadSample is sample i, its data read into buf when buf is large enough.
func (t *Track) ReadSample(i int, buf []byte) (Sample, error) {
	if i < 0 || i >= len(t.samples) {
		return Sample{}, fmt.Errorf("mp4: sample %d of %d", i, len(t.samples))
	}

	s := t.Info(i)

	e := &t.Entries[s.Entry]
	if e.external {
		return s, errUnsupportedf("sample data held in another file")
	}

	if e.encrypted {
		return s, errUnsupportedf("an encrypted %s sample", e.Codec)
	}

	raw := &t.samples[i]
	if raw.off > t.file.src.size || uint64(raw.size) > t.file.src.size-raw.off {
		return Sample{}, errInvalidf("sample %d lies outside the file", i)
	}

	if uint64(raw.size) > math.MaxInt {
		return Sample{}, errUnsupportedf("sample %d of %d bytes", i, raw.size)
	}

	if cap(buf) < s.Size {
		buf = make([]byte, s.Size)
	}

	s.Data = buf[:s.Size]

	if err := t.file.src.read(s.Data, uint64(s.Offset)); err != nil {
		return Sample{}, err
	}

	return s, nil
}

// Sample is sample i with its data.
func (t *Track) Sample(i int) (Sample, error) {
	return t.ReadSample(i, nil)
}

// Samples yields every sample of the track in decoding order.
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

// Time converts ticks of the track's timescale to a duration.
func (t *Track) Time(ticks int64) time.Duration {
	return ticksToDuration(ticks, t.Timescale)
}

func ticksToDuration(ticks int64, scale uint32) time.Duration {
	if scale == 0 {
		return 0
	}

	u := uint64(ticks)
	if ticks < 0 {
		u = -u
	}

	hi, lo := bits.Mul64(u, uint64(time.Second))
	if hi >= uint64(scale) {
		if ticks < 0 {
			return time.Duration(-1 << 63)
		}

		return time.Duration(1<<63 - 1)
	}

	q, _ := bits.Div64(hi, lo, uint64(scale))
	if q > 1<<63-1 {
		q = 1<<63 - 1
	}

	if ticks < 0 {
		return -time.Duration(q)
	}

	return time.Duration(q)
}
