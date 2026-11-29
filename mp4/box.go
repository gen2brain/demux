package mp4

import (
	"errors"
	"io"
	"math"
)

type reader struct {
	b   []byte
	i   int
	err bool
}

func (r *reader) remaining() int {
	if r.err {
		return 0
	}

	return len(r.b) - r.i
}

func (r *reader) fail() {
	r.err = true
	r.i = len(r.b)
}

func (r *reader) bytes(n int) []byte {
	if n < 0 || r.remaining() < n {
		r.fail()

		return nil
	}

	v := r.b[r.i : r.i+n]
	r.i += n

	return v
}

func (r *reader) skip(n int) {
	r.bytes(n)
}

func (r *reader) uint(n int) uint64 {
	var v uint64

	for _, c := range r.bytes(n) {
		v = v<<8 | uint64(c)
	}

	return v
}

func (r *reader) u8() uint8   { return uint8(r.uint(1)) }
func (r *reader) u16() uint16 { return uint16(r.uint(2)) }
func (r *reader) u32() uint32 { return uint32(r.uint(4)) }
func (r *reader) u64() uint64 { return r.uint(8) }

func (r *reader) count() int {
	v := r.u32()
	if v > math.MaxInt32 {
		r.fail()

		return 0
	}

	return int(v)
}

func (r *reader) str4() string {
	b := r.bytes(4)
	if b == nil {
		return ""
	}

	return fourCC(b)
}

func (r *reader) fullBox() (uint8, uint32) {
	v := r.u32()

	return uint8(v >> 24), v & 0xffffff
}

var boxNames = func() map[[4]byte]string {
	m := make(map[[4]byte]string)

	for _, s := range []string{
		"ftyp", "moov", "mvhd", "trak", "tkhd", "edts", "elst", "mdia", "mdhd",
		"hdlr", "minf", "dinf", "dref", "url ", "urn ", "stbl", "stsd", "stts",
		"ctts", "stsc", "stsz", "stz2", "stco", "co64", "stss", "mvex", "mehd",
		"trex", "moof", "mfhd", "traf", "tfhd", "tfdt", "trun", "mdat", "free",
		"skip", "uuid", "avc1", "avc2", "avc3", "avc4", "avcC", "encv", "enca",
		"sinf", "frma", "mp4a", "esds", "vide", "soun", "hvcC", "av1C", "vpcC",
		"dOps", "dfLa", "dac3", "dec3", "alac", "pasp", "colr", "btrt", "sidx",
		"styp", "mfra", "udta", "meta",
	} {
		m[[4]byte([]byte(s))] = s
	}

	return m
}()

func fourCC(b []byte) string {
	if s, ok := boxNames[[4]byte(b)]; ok {
		return s
	}

	return string(b)
}

func eachBox(b []byte, fn func(typ string, payload []byte) error) error {
	r := &reader{b: b}

	for r.remaining() >= 8 {
		start := r.i
		size := uint64(r.u32())
		typ := r.str4()
		head := 8

		switch size {
		case 1:
			size = r.u64()
			head = 16
		case 0:
			size = uint64(len(b) - start)
		}

		if r.err || size < uint64(head) || size > uint64(len(b)-start) {
			return ErrInvalid
		}

		payload := b[start+head : start+int(size)]

		if typ == "uuid" {
			r.i = start + int(size)

			continue
		}

		if err := fn(typ, payload); err != nil {
			return err
		}

		r.i = start + int(size)
	}

	if r.err {
		return ErrInvalid
	}

	return nil
}

func child(b []byte, want string) []byte {
	var found []byte

	_ = eachBox(b, func(typ string, payload []byte) error {
		if found == nil && typ == want {
			found = payload
		}

		return nil
	})

	return found
}

type source struct {
	r    io.ReaderAt
	size uint64
}

func (s *source) at(off, n uint64) ([]byte, error) {
	if off > s.size || n > s.size-off {
		return nil, ErrInvalid
	}

	buf := make([]byte, n)

	if err := s.read(buf, off); err != nil {
		return nil, err
	}

	return buf, nil
}

func (s *source) read(buf []byte, off uint64) error {
	if off > s.size || uint64(len(buf)) > s.size-off {
		return ErrInvalid
	}

	_, err := io.ReadFull(io.NewSectionReader(s.r, int64(off), int64(len(buf))), buf)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return ErrInvalid
	}

	return err
}

func (s *source) eachBox(fn func(typ string, start, off, n uint64) error) error {
	for start := uint64(0); start+8 <= s.size; {
		b, err := s.at(start, 8)
		if err != nil {
			return err
		}

		r := &reader{b: b}
		size := uint64(r.u32())
		typ := r.str4()
		head := uint64(8)

		switch size {
		case 1:
			b, err = s.at(start+8, 8)
			if err != nil {
				return err
			}

			size = (&reader{b: b}).u64()
			head = 16
		case 0:
			size = s.size - start
		}

		if size < head || size > s.size-start {
			return ErrInvalid
		}

		if err := fn(typ, start, start+head, size-head); err != nil {
			return err
		}

		start += size
	}

	return nil
}
