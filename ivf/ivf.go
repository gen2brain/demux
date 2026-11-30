/*
Package ivf reads the frames of an IVF file, the raw container of VP8, VP9 and
AV1 streams.

[Open] indexes every frame of a file without reading its media data, beyond the
first bytes of each frame that tell a key frame.

	f, err := ivf.Open(r, size)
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

[ErrInvalid] means the file is malformed, [ErrUnsupported] that its header
version is not 0.
*/
package ivf

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"iter"
	"time"
)

var (
	ErrInvalid     = errors.New("ivf: invalid file")
	ErrUnsupported = errors.New("ivf: unsupported feature")
)

const (
	fileHeaderSize  = 32
	frameHeaderSize = 12
	peek            = 256
)

// File is an opened IVF file.
type File struct {
	// FourCC is the codec, such as "VP80", "VP90" or "AV01".
	FourCC string

	// Width and Height are from the file header.
	Width, Height int

	// Rate and Scale are the time base: a timestamp t is t*Scale/Rate seconds.
	Rate, Scale uint32

	// Frames is the header's frame count, which writers often leave at 0.
	Frames uint32

	track *Track
	r     io.ReaderAt
}

// Track is the video track of a file and the index of its frames.
type Track struct {
	// FourCC, Width and Height repeat the file header.
	FourCC        string
	Width, Height int

	samples []sample
	file    *File
}

// Sample is one frame of a track.
type Sample struct {
	// Data is the frame, nil from Info.
	Data []byte

	// Timestamp is the frame header's timestamp in the time base, PTS the same as a duration.
	Timestamp int64
	PTS       time.Duration

	// Key reports a key frame of VP8, VP9 or AV1; always false for another codec.
	Key bool

	// Offset and Size locate Data in the file.
	Offset int64
	Size   int
}

type sample struct {
	off  int64
	size uint32
	ts   int64
	key  bool
}

// Open indexes the file r of size bytes.
func Open(r io.ReaderAt, size int64) (*File, error) {
	var h [fileHeaderSize]byte
	if _, err := r.ReadAt(h[:], 0); err != nil {
		return nil, fmt.Errorf("%w: no header", ErrInvalid)
	}

	if string(h[:4]) != "DKIF" {
		return nil, fmt.Errorf("%w: not an IVF file", ErrInvalid)
	}

	if v := binary.LittleEndian.Uint16(h[4:]); v != 0 {
		return nil, fmt.Errorf("%w: version %d", ErrUnsupported, v)
	}

	hdr := int64(binary.LittleEndian.Uint16(h[6:]))
	if hdr < fileHeaderSize {
		return nil, fmt.Errorf("%w: header size %d", ErrInvalid, hdr)
	}

	f := &File{
		FourCC: string(h[8:12]),
		Width:  int(binary.LittleEndian.Uint16(h[12:])),
		Height: int(binary.LittleEndian.Uint16(h[14:])),
		Rate:   binary.LittleEndian.Uint32(h[16:]),
		Scale:  binary.LittleEndian.Uint32(h[20:]),
		Frames: binary.LittleEndian.Uint32(h[24:]),
		r:      r,
	}

	t := &Track{FourCC: f.FourCC, Width: f.Width, Height: f.Height, file: f}
	f.track = t

	var fh [frameHeaderSize]byte

	head := make([]byte, peek)
	reduced := false

	for off := hdr; off+frameHeaderSize <= size; {
		if _, err := r.ReadAt(fh[:], off); err != nil {
			return nil, err
		}

		n := int64(binary.LittleEndian.Uint32(fh[:]))
		off += frameHeaderSize

		if n > size-off {
			break
		}

		b := head[:min(n, peek)]
		if _, err := r.ReadAt(b, off); err != nil {
			return nil, err
		}

		t.samples = append(t.samples, sample{
			off:  off,
			size: uint32(n),
			ts:   int64(binary.LittleEndian.Uint64(fh[4:])),
			key:  key(f.FourCC, b, &reduced),
		})

		off += n
	}

	return f, nil
}

// Video is the file's only track.
func (f *File) Video() *Track {
	return f.track
}

// Duration converts a timestamp in the time base, assuming 1/30 s when the header has none.
func (f *File) Duration(ts int64) time.Duration {
	rate, scale := int64(f.Rate), int64(f.Scale)
	if rate == 0 || scale == 0 {
		rate, scale = 30, 1
	}

	return time.Duration(ts * scale * int64(time.Second) / rate)
}

// Len is the number of frames in the track, 0 for a nil track.
func (t *Track) Len() int {
	if t == nil {
		return 0
	}

	return len(t.samples)
}

// Info is frame i without its data. It panics unless 0 <= i < Len.
func (t *Track) Info(i int) Sample {
	s := &t.samples[i]

	return Sample{
		Timestamp: s.ts,
		PTS:       t.file.Duration(s.ts),
		Key:       s.key,
		Offset:    s.off,
		Size:      int(s.size),
	}
}

// ReadSample is frame i, its data read into buf when buf is large enough.
func (t *Track) ReadSample(i int, buf []byte) (Sample, error) {
	if i < 0 || i >= t.Len() {
		return Sample{}, fmt.Errorf("ivf: frame %d of %d", i, t.Len())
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
	s := &t.samples[i]

	return t.file.Duration(s.ts), s.key
}

// SampleData is the data of frame i, read into buf when it fits; IVF carries no codec configuration.
func (t *Track) SampleData(i int, buf []byte) (data, config []byte, err error) {
	s, err := t.ReadSample(i, buf)
	if err != nil {
		return nil, nil, err
	}

	return s.Data, nil, nil
}
