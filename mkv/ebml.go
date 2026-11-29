package mkv

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
)

const (
	idEBML          = 0x1a45dfa3
	idDocType       = 0x4282
	idSegment       = 0x18538067
	idSeekHead      = 0x114d9b74
	idInfo          = 0x1549a966
	idTimestampScal = 0x2ad7b1
	idDuration      = 0x4489
	idTracks        = 0x1654ae6b
	idTrackEntry    = 0xae
	idTrackNumber   = 0xd7
	idTrackType     = 0x83
	idCodecID       = 0x86
	idCodecPrivate  = 0x63a2
	idDefaultDur    = 0x23e383
	idCodecDelay    = 0x56aa
	idLanguage      = 0x22b59c
	idVideo         = 0xe0
	idPixelWidth    = 0xb0
	idPixelHeight   = 0xba
	idDisplayWidth  = 0x54b0
	idDisplayHeight = 0x54ba
	idEncodings     = 0x6d80
	idEncoding      = 0x6240
	idEncScope      = 0x5032
	idEncType       = 0x5033
	idCompression   = 0x5034
	idCompAlgo      = 0x4254
	idCompSettings  = 0x4255
	idEncryption    = 0x5035
	idCluster       = 0x1f43b675
	idTimestamp     = 0xe7
	idSimpleBlock   = 0xa3
	idBlockGroup    = 0xa0
	idBlock         = 0xa1
	idReference     = 0xfb
	idBlockDuration = 0x9b
	idCues          = 0x1c53bb6b
	idTags          = 0x1254c367
	idChapters      = 0x1043a770
	idAttachments   = 0x1941a469
	idVoid          = 0xec
	idCRC32         = 0xbf
)

const unknownSize = -1

func topLevel(id uint32) bool {
	switch id {
	case idSeekHead, idInfo, idTracks, idCluster, idCues, idTags, idChapters, idAttachments, idSegment, idEBML:
		return true
	}

	return false
}

func vintLength(b byte) int {
	for n := 1; n <= 8; n++ {
		if b&(0x80>>(n-1)) != 0 {
			return n
		}
	}

	return 0
}

func readID(b []byte) (uint32, int, bool) {
	if len(b) == 0 {
		return 0, 0, false
	}

	n := vintLength(b[0])
	if n == 0 || n > 4 || len(b) < n {
		return 0, 0, false
	}

	var id uint32
	for _, c := range b[:n] {
		id = id<<8 | uint32(c)
	}

	return id, n, true
}

func readSize(b []byte) (int64, int, bool) {
	if len(b) == 0 {
		return 0, 0, false
	}

	n := vintLength(b[0])
	if n == 0 || len(b) < n {
		return 0, 0, false
	}

	v := uint64(b[0]) & (0xff >> n)
	ones := v == 0xff>>n

	for _, c := range b[1:n] {
		v = v<<8 | uint64(c)
		ones = ones && c == 0xff
	}

	if ones {
		return unknownSize, n, true
	}

	if v > math.MaxInt64/2 {
		return 0, 0, false
	}

	return int64(v), n, true
}

type element struct {
	id         uint32
	size       int64
	start, off int64
}

func (e element) end() int64 {
	return e.off + e.size
}

type source struct {
	r    io.ReaderAt
	size int64

	win    []byte
	winOff int64
}

const window = 64 << 10

func (s *source) read(buf []byte, off int64) error {
	if off < 0 || off > s.size || int64(len(buf)) > s.size-off {
		return errInvalidf("a read of %d bytes at %d past the end of the file", len(buf), off)
	}

	_, err := io.ReadFull(io.NewSectionReader(s.r, off, int64(len(buf))), buf)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errInvalidf("the file ends early")
	}

	return err
}

func (s *source) peek(off int64, n int) ([]byte, error) {
	if off < 0 || off >= s.size {
		return nil, nil
	}

	n = int(min(int64(n), s.size-off))

	if off < s.winOff || off+int64(n) > s.winOff+int64(len(s.win)) {
		if s.win == nil {
			s.win = make([]byte, window)
		}

		s.win = s.win[:min(window, s.size-off)]
		s.winOff = off

		if err := s.read(s.win, off); err != nil {
			s.win = s.win[:0]

			return nil, err
		}
	}

	return s.win[off-s.winOff:][:n], nil
}

func (s *source) element(off int64) (element, bool, error) {
	b, err := s.peek(off, 12)
	if err != nil || len(b) == 0 {
		return element{}, false, err
	}

	id, n, ok := readID(b)
	if !ok {
		return element{}, false, errInvalidf("a bad element ID at %d", off)
	}

	size, m, ok := readSize(b[n:])
	if !ok {
		return element{}, false, errInvalidf("a bad element size at %d", off)
	}

	e := element{id: id, size: size, start: off, off: off + int64(n+m)}

	if size != unknownSize && size > s.size-e.off {
		e.size = s.size - e.off
	}

	return e, true, nil
}

func (s *source) body(e element, limit int64) ([]byte, error) {
	if e.size == unknownSize || e.size > limit {
		return nil, errUnsupportedf("an element 0x%x of %d bytes", e.id, e.size)
	}

	b := make([]byte, e.size)

	return b, s.read(b, e.off)
}

type reader struct {
	b []byte
}

func (r *reader) next() (uint32, []byte, bool) {
	id, n, ok := readID(r.b)
	if !ok {
		return 0, nil, false
	}

	size, m, ok := readSize(r.b[n:])
	if !ok || size == unknownSize || size > int64(len(r.b)-n-m) {
		return 0, nil, false
	}

	body := r.b[n+m:][:size]
	r.b = r.b[n+m+int(size):]

	return id, body, true
}

func uintOf(b []byte) uint64 {
	var v uint64

	for _, c := range b[:min(len(b), 8)] {
		v = v<<8 | uint64(c)
	}

	return v
}

func floatOf(b []byte) float64 {
	switch len(b) {
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b))
	}

	return 0
}

func stringOf(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}

	return string(b)
}
