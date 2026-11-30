/*
Package ps reads the elementary streams of an MPEG-1 or MPEG-2 program stream,
such as an .mpg, .mpeg or .vob file.

[Open] indexes every PES packet of a file through its headers, without reading
the payloads. A sample is the payload of one PES packet: a program stream does
not mark frame boundaries, so a codec's parser splits samples into frames.

	f, err := ps.Open(r, size)
	if err != nil {
		return err
	}

	for s, err := range f.Audio().Samples() {
		if err != nil {
			return err
		}

		_ = s.Data
	}

Private stream 1 (DVD AC-3, DTS and LPCM) is one stream whose payloads keep
their substream header.

# Errors

[ErrInvalid] means the file does not start with a pack header.
*/
package ps

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"time"
)

var ErrInvalid = errors.New("ps: invalid file")

// Stream IDs.
const (
	PrivateStream1 = 0xbd
	AudioFirst     = 0xc0
	AudioLast      = 0xdf
	VideoFirst     = 0xe0
	VideoLast      = 0xef
)

// NoTime marks a packet without a PTS or DTS.
const NoTime = -1

// File is an opened program stream.
type File struct {
	// MPEG2 reports MPEG-2 pack headers, false for MPEG-1.
	MPEG2 bool

	// Start is the earliest PTS of any stream in 90 kHz units, NoTime when no packet has one.
	Start int64

	// Streams are in the order their first packet appears.
	Streams []*Stream

	r io.ReaderAt
}

// Stream is one elementary stream of a file and the index of its PES packets.
type Stream struct {
	// ID is the PES stream ID.
	ID int

	samples []sample
	file    *File
}

// Sample is the payload of one PES packet.
type Sample struct {
	// Data is the payload, nil from Info.
	Data []byte

	// PTS and DTS are in 90 kHz units, NoTime when the packet has none.
	PTS, DTS int64

	// Offset and Size locate Data in the file.
	Offset int64
	Size   int
}

type sample struct {
	off  int64
	size uint32
	pts  int64
	dts  int64
	time time.Duration
}

// Video is the first video stream, or nil.
func (f *File) Video() *Stream {
	return f.first(VideoFirst, VideoLast)
}

// Audio is the first MPEG audio stream, or nil.
func (f *File) Audio() *Stream {
	return f.first(AudioFirst, AudioLast)
}

func (f *File) first(lo, hi int) *Stream {
	for _, s := range f.Streams {
		if s.ID >= lo && s.ID <= hi {
			return s
		}
	}

	return nil
}

// Duration converts a 90 kHz time relative to Start.
func (f *File) Duration(t int64) time.Duration {
	if f.Start == NoTime || t == NoTime {
		return 0
	}

	return time.Duration(t-f.Start) * time.Second / 90000
}

// Len is the number of packets in the stream, 0 for a nil stream.
func (s *Stream) Len() int {
	if s == nil {
		return 0
	}

	return len(s.samples)
}

// Info is packet i without its data. It panics unless 0 <= i < Len.
func (s *Stream) Info(i int) Sample {
	p := &s.samples[i]

	return Sample{PTS: p.pts, DTS: p.dts, Offset: p.off, Size: int(p.size)}
}

// ReadSample is packet i, its data read into buf when buf is large enough.
func (s *Stream) ReadSample(i int, buf []byte) (Sample, error) {
	if i < 0 || i >= s.Len() {
		return Sample{}, fmt.Errorf("ps: packet %d of %d", i, s.Len())
	}

	p := s.Info(i)

	if cap(buf) < p.Size {
		buf = make([]byte, p.Size)
	}

	p.Data = buf[:p.Size]

	if _, err := s.file.r.ReadAt(p.Data, p.Offset); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}

		return Sample{}, err
	}

	return p, nil
}

// Sample is packet i with its data.
func (s *Stream) Sample(i int) (Sample, error) {
	return s.ReadSample(i, nil)
}

// Samples yields every packet of the stream in order.
func (s *Stream) Samples() iter.Seq2[Sample, error] {
	return func(yield func(Sample, error) bool) {
		for i := range s.Len() {
			p, err := s.Sample(i)
			if !yield(p, err) || err != nil {
				return
			}
		}
	}
}

// SampleTime is the time of packet i from the last PTS at or before it, relative to Start, and whether it is a random access point, which only an audio packet is.
func (s *Stream) SampleTime(i int) (time.Duration, bool) {
	return s.samples[i].time, s.ID >= AudioFirst && s.ID <= AudioLast
}

// SampleData is the payload of packet i, read into buf when it fits; a program stream carries no codec configuration.
func (s *Stream) SampleData(i int, buf []byte) (data, config []byte, err error) {
	p, err := s.ReadSample(i, buf)
	if err != nil {
		return nil, nil, err
	}

	return p.Data, nil, nil
}
