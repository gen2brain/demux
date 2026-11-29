// Package avi reads RIFF AVI files, including OpenDML files larger than 1 GB.
package avi

import (
	"encoding/binary"
	"errors"
	"io"
	"iter"
	"time"
)

var (
	// ErrInvalid reports a malformed file.
	ErrInvalid = errors.New("avi: invalid data")
	// ErrUnsupported reports a well-formed file this package does not read.
	ErrUnsupported = errors.New("avi: unsupported")
)

// File is an opened AVI file.
type File struct {
	// MicroSecPerFrame, Flags, Width and Height are from the main header.
	MicroSecPerFrame uint32
	Flags            uint32
	Width, Height    int

	// TotalFrames is the OpenDML frame count when present, else the main header's.
	TotalFrames uint32

	Streams []*Stream

	r          io.ReaderAt
	size       int64
	superIndex [][]byte
}

// Stream is one stream of a file and the index of its chunks.
type Stream struct {
	// Type is "vids", "auds", "txts" or "mids", and Handler the stream header's codec code.
	Type, Handler string

	// Scale, Rate, Start, Length and SampleSize are from the stream header; Rate/Scale is ticks per second.
	Scale, Rate   uint32
	Start, Length uint32
	SampleSize    uint32

	// Name is the stream name, empty when there is none.
	Name string

	// Video is set for a video stream, Audio for an audio stream.
	Video *BitmapInfo
	Audio *WaveFormat

	// AspectX and AspectY are the display aspect from the OpenDML video properties, 0 when absent.
	AspectX, AspectY int

	samples []sample
	file    *File
}

// BitmapInfo is the format of a video stream.
type BitmapInfo struct {
	Width, Height int
	BitCount      int

	// Compression is the four-character code of the codec.
	Compression string

	// Extra is the codec data after the header, such as an MPEG-4 VOL.
	Extra []byte
}

// WaveFormat is the format of an audio stream.
type WaveFormat struct {
	// Tag is the format tag, taken from the subformat for WAVEFORMATEXTENSIBLE.
	Tag uint16

	Channels       int
	SampleRate     int
	AvgBytesPerSec int
	BlockAlign     int
	BitsPerSample  int

	// Extra is the data after the cbSize field.
	Extra []byte
}

// Sample is one chunk of a stream.
type Sample struct {
	// Data is nil when the sample was looked up by [Stream.Info].
	Data []byte

	// Ticks is the sample's start in the stream's Scale/Rate units, Start included.
	Ticks int64

	// Key reports a keyframe; every chunk is key when the file has no index.
	Key bool

	// Offset and Size locate the chunk data in the file.
	Offset int64
	Size   int
}

type sample struct {
	offset int64
	size   uint32
	key    bool
	ticks  int64
}

// Open indexes the file r of size bytes.
func Open(r io.ReaderAt, size int64) (*File, error) {
	f := &File{r: r, size: size}
	if err := f.parse(); err != nil {
		return nil, err
	}

	return f, nil
}

// Video is the first video stream, or nil.
func (f *File) Video() *Stream {
	for _, s := range f.Streams {
		if s.Type == "vids" {
			return s
		}
	}

	return nil
}

// Audio is the first audio stream, or nil.
func (f *File) Audio() *Stream {
	for _, s := range f.Streams {
		if s.Type == "auds" {
			return s
		}
	}

	return nil
}

// Len is the number of samples in the stream, 0 for a nil stream.
func (s *Stream) Len() int {
	if s == nil {
		return 0
	}

	return len(s.samples)
}

// Time converts ticks of the stream to a duration.
func (s *Stream) Time(ticks int64) time.Duration {
	if s.Rate == 0 {
		return 0
	}
	sec, rem := ticks*int64(s.Scale)/int64(s.Rate), ticks*int64(s.Scale)%int64(s.Rate)

	return time.Duration(sec)*time.Second + time.Duration(rem)*time.Second/time.Duration(s.Rate)
}

// SampleTime is the presentation time of sample i and whether it is a keyframe.
func (s *Stream) SampleTime(i int) (time.Duration, bool) {
	e := &s.samples[i]

	return s.Time(e.ticks), e.key
}

// SampleData is the data of sample i, read into buf when it fits, and the codec data of the stream.
func (s *Stream) SampleData(i int, buf []byte) (data, config []byte, err error) {
	smp, err := s.ReadSample(i, buf)
	if s.Video != nil {
		config = s.Video.Extra
	} else if s.Audio != nil {
		config = s.Audio.Extra
	}

	return smp.Data, config, err
}

// Info is sample i without its data. It panics unless 0 <= i < Len.
func (s *Stream) Info(i int) Sample {
	e := &s.samples[i]

	return Sample{Ticks: e.ticks, Key: e.key, Offset: e.offset, Size: int(e.size)}
}

// ReadSample is sample i, its data read into buf when buf is large enough.
func (s *Stream) ReadSample(i int, buf []byte) (Sample, error) {
	smp := s.Info(i)
	if cap(buf) < smp.Size {
		buf = make([]byte, smp.Size)
	}
	buf = buf[:smp.Size]
	if _, err := s.file.r.ReadAt(buf, smp.Offset); err != nil {
		return smp, err
	}
	smp.Data = buf

	return smp, nil
}

// Sample is sample i with its data.
func (s *Stream) Sample(i int) (Sample, error) {
	return s.ReadSample(i, nil)
}

// Samples yields every sample of the stream in file order.
func (s *Stream) Samples() iter.Seq2[Sample, error] {
	return func(yield func(Sample, error) bool) {
		for i := range s.Len() {
			if !yield(s.Sample(i)) {
				return
			}
		}
	}
}

func le16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }

func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

func le64(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

// ParseBitmapInfo parses a BITMAPINFOHEADER, such as a Matroska VfW codec private.
func ParseBitmapInfo(b []byte) (*BitmapInfo, error) {
	if len(b) < 40 {
		return nil, ErrInvalid
	}
	h := int32(le32(b[8:]))
	if h < 0 {
		h = -h
	}
	bi := &BitmapInfo{Width: int(int32(le32(b[4:]))), Height: int(h), BitCount: int(le16(b[14:])), Compression: fourcc(b[16:20])}
	extra := max(40, min(int(le32(b)), len(b)))
	if extra < len(b) {
		bi.Extra = b[extra:]
	}

	return bi, nil
}

// ParseWaveFormat parses a WAVEFORMATEX, such as a Matroska ACM codec private.
func ParseWaveFormat(b []byte) (*WaveFormat, error) {
	if len(b) < 14 {
		return nil, ErrInvalid
	}
	w := &WaveFormat{Tag: le16(b), Channels: int(le16(b[2:])), SampleRate: int(le32(b[4:])), AvgBytesPerSec: int(le32(b[8:])), BlockAlign: int(le16(b[12:]))}
	if len(b) >= 16 {
		w.BitsPerSample = int(le16(b[14:]))
	}
	if len(b) >= 18 {
		n := min(int(le16(b[16:])), len(b)-18)
		w.Extra = b[18 : 18+n]
	}
	if w.Tag == 0xfffe && len(w.Extra) >= 8 {
		w.Tag = le16(w.Extra[6:])
	}

	return w, nil
}

func fourcc(b []byte) string { return string(b[:4]) }
