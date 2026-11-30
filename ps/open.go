package ps

import (
	"bytes"
	"io"
)

const (
	packStart    = 0xba
	endCode      = 0xb9
	systemHeader = 0xbb
	maxHeader    = 6 + 3 + 255
	scanChunk    = 64 << 10
)

func timestamp(b []byte) int64 {
	return int64(b[0]>>1&7)<<30 | int64(b[1])<<22 | int64(b[2]>>1)<<15 | int64(b[3])<<7 | int64(b[4]>>1)
}

func pesHeader(b []byte) (skip int, pts, dts int64, ok bool) {
	pts, dts = NoTime, NoTime

	if len(b) >= 3 && b[0]>>6 == 2 {
		n := 3 + int(b[2])
		if n > len(b) {
			return 0, pts, dts, false
		}

		switch b[1] >> 6 {
		case 2:
			if n >= 8 {
				pts = timestamp(b[3:])
			}
		case 3:
			if n >= 13 {
				pts, dts = timestamp(b[3:]), timestamp(b[8:])
			}
		}

		return n, pts, dts, true
	}

	i := 0
	for i < len(b) && i < 16 && b[i] == 0xff {
		i++
	}

	if i+1 < len(b) && b[i]>>6 == 1 {
		i += 2
	}

	switch {
	case i < len(b) && b[i]>>4 == 2 && i+5 <= len(b):
		return i + 5, timestamp(b[i:]), NoTime, true
	case i < len(b) && b[i]>>4 == 3 && i+10 <= len(b):
		return i + 10, timestamp(b[i:]), timestamp(b[i+5:]), true
	case i < len(b) && b[i] == 0x0f:
		return i + 1, pts, dts, true
	}

	return 0, pts, dts, false
}

func media(id int) bool {
	return id == PrivateStream1 || id >= AudioFirst && id <= VideoLast
}

type scanner struct {
	r    io.ReaderAt
	size int64
	buf  []byte
}

func (s *scanner) read(b []byte, off int64) int {
	if off >= s.size {
		return 0
	}

	n, _ := s.r.ReadAt(b[:min(int64(len(b)), s.size-off)], off)

	return n
}

func (s *scanner) next(off int64) int64 {
	for off+4 <= s.size {
		n := s.read(s.buf, off)
		if n < 4 {
			return s.size
		}

		b := s.buf[:n]
		for i := 0; ; {
			j := bytes.Index(b[i:], []byte{0, 0, 1})
			if j < 0 || i+j+3 >= len(b) {
				break
			}

			i += j

			if b[i+3] >= endCode {
				return off + int64(i)
			}

			i++
		}

		off += int64(n) - 3
	}

	return s.size
}

// Open indexes the program stream r of size bytes.
func Open(r io.ReaderAt, size int64) (*File, error) {
	f := &File{Start: NoTime, r: r}
	s := &scanner{r: r, size: size, buf: make([]byte, scanChunk)}

	var h [maxHeader]byte

	if s.read(h[:5], 0) < 5 || !bytes.Equal(h[:4], []byte{0, 0, 1, packStart}) {
		return nil, ErrInvalid
	}

	f.MPEG2 = h[4]>>6 == 1

	streams := map[int]*Stream{}

	for off := int64(0); off+4 <= size; {
		n := s.read(h[:], off)
		if n < 4 {
			break
		}

		if h[0] != 0 || h[1] != 0 || h[2] != 1 || h[3] < endCode {
			off = s.next(off + 1)
			continue
		}

		id := int(h[3])

		switch {
		case id == endCode:
			off += 4
			continue
		case id == packStart:
			switch {
			case n >= 14 && h[4]>>6 == 1:
				off += 14 + int64(h[13]&7)
			case n >= 12 && h[4]>>4 == 2:
				off += 12
			default:
				off = s.next(off + 1)
			}

			continue
		}

		if n < 6 {
			break
		}

		length := int64(h[4])<<8 | int64(h[5])
		if length == 0 {
			off = s.next(off + 1)
			continue
		}

		start, end := off+6, off+6+length
		if end > size {
			break
		}

		if media(id) {
			skip, pts, dts, ok := pesHeader(h[6:min(n, 6+int(length))])
			if !ok {
				off = s.next(off + 1)
				continue
			}

			if int64(skip) < length {
				st := streams[id]
				if st == nil {
					st = &Stream{ID: id, file: f}
					streams[id] = st
					f.Streams = append(f.Streams, st)
				}

				st.samples = append(st.samples, sample{
					off:  start + int64(skip),
					size: uint32(length - int64(skip)),
					pts:  pts,
					dts:  dts,
				})

				if pts != NoTime && (f.Start == NoTime || pts < f.Start) {
					f.Start = pts
				}
			}
		}

		off = end
	}

	for _, st := range f.Streams {
		var last int64 = NoTime

		for i := range st.samples {
			if p := st.samples[i].pts; p != NoTime {
				last = p
			}

			st.samples[i].time = f.Duration(last)
		}
	}

	return f, nil
}
