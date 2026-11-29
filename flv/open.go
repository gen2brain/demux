package flv

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"time"
)

const peek = 16

const (
	packetStart       = 0
	packetCoded       = 1
	packetEnd         = 2
	packetCodedX      = 3
	packetMetadata    = 4
	packetTSStart     = 5
	packetMultitrack  = 6
	packetModEx       = 7
	audioMultichannel = 4
	audioMultitrack   = 5
	frameKey          = 1
	frameCommand      = 5
	oneTrack          = 0
	manyCodecs        = 2
)

var soundRates = [4]int{5512, 11025, 22050, 44100}

type tag struct {
	off  int64
	size int
	dts  time.Duration
	head []byte
	body []byte
}

func u24(b []byte) int {
	return int(b[0])<<16 | int(b[1])<<8 | int(b[2])
}

func s24(b []byte) int {
	return int(int32(uint32(u24(b))<<8) >> 8)
}

// Open indexes the file r of size bytes.
func Open(r io.ReaderAt, size int64) (*File, error) {
	f := &File{r: r}

	var h [9]byte
	if err := f.read(h[:], 0); err != nil {
		return nil, errInvalidf("no header")
	}

	if string(h[:3]) != "FLV" {
		return nil, errInvalidf("not an FLV file")
	}

	f.Version = int(h[3])

	data := int64(binary.BigEndian.Uint32(h[5:]))
	if data < 9 || data > size {
		return nil, errInvalidf("header size %d", data)
	}

	var last time.Duration

	buf := make([]byte, 11+peek)

	for p := data + 4; p+11 <= size; {
		b := buf[:min(int64(len(buf)), size-p)]
		if err := f.read(b, p); err != nil {
			return nil, err
		}

		n := u24(b[1:])
		end := p + 11 + int64(n)

		ok, err := f.intact(b, end, size)
		if err != nil {
			return nil, err
		}

		if !ok {
			if p, err = f.resync(p+1, size); err != nil {
				return nil, err
			}

			continue
		}

		if b[0]&0x20 != 0 {
			return nil, errUnsupportedf("encrypted tag at %d", p)
		}

		t := tag{
			off:  p + 11,
			size: n,
			dts:  time.Duration(uint32(u24(b[4:]))|uint32(b[7])<<24) * time.Millisecond,
			head: b[11:min(len(b), 11+n)],
		}

		switch b[0] & 0x1f {
		case TagVideo:
			err = f.video(&t)
		case TagAudio:
			err = f.audio(&t)
		case TagScript:
			err = f.script(&t)
		}

		if err != nil {
			return nil, err
		}

		last = max(last, t.dts)
		p = end + 4
	}

	f.finish(last)

	return f, nil
}

func plausible(b []byte) bool {
	return b[0]&0xc0 == 0 && b[8] == 0 && b[9] == 0 && b[10] == 0
}

func known(typ byte) bool {
	switch typ & 0x1f {
	case TagAudio, TagVideo, TagScript:
		return true
	}

	return false
}

func (f *File) intact(head []byte, end, size int64) (bool, error) {
	if !plausible(head) || end > size {
		return false, nil
	}

	if end+4 > size {
		return true, nil
	}

	var b [15]byte

	t := b[:min(int64(len(b)), size-end)]
	if err := f.read(t, end); err != nil {
		return false, err
	}

	if binary.BigEndian.Uint32(t) == uint32(u24(head[1:])+11) {
		return true, nil
	}

	return len(t) < 15 || plausible(t[4:]) && known(t[4]), nil
}

func (f *File) resync(from, size int64) (int64, error) {
	buf := make([]byte, 1<<16)

	for at := from; at+11 <= size; at += int64(len(buf)) - 11 {
		b := buf[:min(int64(len(buf)), size-at)]
		if err := f.read(b, at); err != nil {
			return 0, err
		}

		for i := 0; i+11 <= len(b); i++ {
			if !known(b[i]) || !plausible(b[i:]) {
				continue
			}

			q := at + int64(i)
			end := q + 11 + int64(u24(b[i+1:]))

			if end+4 > size {
				continue
			}

			var t [4]byte
			if err := f.read(t[:], end); err != nil {
				return 0, err
			}

			if int64(binary.BigEndian.Uint32(t[:])) == end-q {
				return q, nil
			}
		}

		if len(b) < len(buf) {
			break
		}
	}

	return size, nil
}

func (f *File) read(b []byte, off int64) error {
	n, err := f.r.ReadAt(b, off)
	if n == len(b) {
		return nil
	}

	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}

	return err
}

func (f *File) whole(t *tag) ([]byte, error) {
	if t.body == nil {
		t.body = make([]byte, t.size)
		if err := f.read(t.body, t.off); err != nil {
			return nil, err
		}
	}

	return t.body, nil
}

func (f *File) bytes(t *tag, from, to int) ([]byte, error) {
	if to <= len(t.head) {
		return bytes.Clone(t.head[from:to]), nil
	}

	b, err := f.whole(t)
	if err != nil {
		return nil, err
	}

	return bytes.Clone(b[from:to]), nil
}

func (f *File) track(typ, id, codec int, fourcc string) (*Track, error) {
	for _, t := range f.Tracks {
		if t.Type != typ || t.ID != id {
			continue
		}

		if t.CodecID != codec || t.FourCC != fourcc {
			return nil, errUnsupportedf("a track changes codec")
		}

		return t, nil
	}

	t := &Track{Type: typ, ID: id, CodecID: codec, FourCC: fourcc, cur: -1, file: f}
	f.Tracks = append(f.Tracks, t)

	return t, nil
}

func (t *Track) config(b []byte) {
	if len(b) == 0 {
		return
	}

	for i, c := range t.Configs {
		if bytes.Equal(c, b) {
			t.cur = i

			return
		}
	}

	t.Configs = append(t.Configs, b)
	t.cur = len(t.Configs) - 1
}

func (t *Track) add(off int64, size int, dts, cts time.Duration, key bool) {
	if size <= 0 {
		return
	}

	t.samples = append(t.samples, sample{off: off, size: uint32(size), dts: dts, cts: cts, config: int32(t.cur), key: key})
}

type reader struct {
	f   *File
	t   *tag
	b   []byte
	pos int
}

func (r *reader) take(n int) ([]byte, error) {
	if n < 0 || r.pos+n > r.t.size {
		return nil, errInvalidf("tag at %d is short", r.t.off-11)
	}

	if r.pos+n > len(r.b) {
		b, err := r.f.whole(r.t)
		if err != nil {
			return nil, err
		}

		r.b = b
	}

	b := r.b[r.pos : r.pos+n]
	r.pos += n

	return b, nil
}

func (r *reader) byte() (int, error) {
	b, err := r.take(1)
	if err != nil {
		return 0, err
	}

	return int(b[0]), nil
}

func (r *reader) modEx(pt int, nano *time.Duration) (int, error) {
	for pt == packetModEx {
		n, err := r.byte()
		if err != nil {
			return 0, err
		}

		n++

		if n == 256 {
			b, err := r.take(2)
			if err != nil {
				return 0, err
			}

			n = int(binary.BigEndian.Uint16(b)) + 1
		}

		data, err := r.take(n)
		if err != nil {
			return 0, err
		}

		next, err := r.byte()
		if err != nil {
			return 0, err
		}

		if next>>4 == 0 && n >= 3 {
			*nano = time.Duration(u24(data))
		}

		pt = next & 15
	}

	return pt, nil
}

type part struct {
	fourcc string
	id     int
	from   int
	to     int
}

func (r *reader) parts(multi bool) (int, []part, error) {
	if !multi {
		cc, err := r.take(4)
		if err != nil {
			return 0, nil, err
		}

		return 0, []part{{fourcc: string(cc), from: r.pos, to: r.t.size}}, nil
	}

	b, err := r.byte()
	if err != nil {
		return 0, nil, err
	}

	kind, pt := b>>4, b&15

	var fourcc string

	if kind != manyCodecs {
		cc, err := r.take(4)
		if err != nil {
			return 0, nil, err
		}

		fourcc = string(cc)
	}

	var out []part

	for r.pos < r.t.size {
		if kind == manyCodecs {
			cc, err := r.take(4)
			if err != nil {
				return 0, nil, err
			}

			fourcc = string(cc)
		}

		id, err := r.byte()
		if err != nil {
			return 0, nil, err
		}

		n := r.t.size - r.pos

		if kind != oneTrack {
			s, err := r.take(3)
			if err != nil {
				return 0, nil, err
			}

			n = u24(s)
		}

		if r.pos+n > r.t.size {
			return 0, nil, errInvalidf("multitrack tag at %d overruns", r.t.off-11)
		}

		out = append(out, part{fourcc: fourcc, id: id, from: r.pos, to: r.pos + n})
		r.pos += n

		if kind == oneTrack {
			break
		}
	}

	return pt, out, nil
}

func (f *File) video(t *tag) error {
	if t.size == 0 {
		return nil
	}

	b0 := int(t.head[0])

	if b0&0x80 == 0 {
		return f.legacyVideo(t, b0>>4, b0&15)
	}

	frame, pt := b0>>4&7, b0&15

	r := &reader{f: f, t: t, b: t.head, pos: 1}

	var nano time.Duration

	pt, err := r.modEx(pt, &nano)
	if err != nil {
		return err
	}

	if frame == frameCommand && pt != packetMetadata {
		return nil
	}

	multi := pt == packetMultitrack

	inner, parts, err := r.parts(multi)
	if err != nil {
		return err
	}

	if multi {
		pt = inner
	}

	for _, p := range parts {
		tr, err := f.track(TagVideo, p.id, 0, p.fourcc)
		if err != nil {
			return err
		}

		switch pt {
		case packetStart, packetTSStart:
			c, err := f.bytes(t, p.from, p.to)
			if err != nil {
				return err
			}

			tr.config(c)
		case packetCoded, packetCodedX:
			from := p.from

			var cts time.Duration

			if pt == packetCoded && (p.fourcc == "avc1" || p.fourcc == "hvc1") {
				if p.to-from < 3 {
					return errInvalidf("tag at %d is short", t.off-11)
				}

				c, err := f.bytes(t, from, from+3)
				if err != nil {
					return err
				}

				cts = time.Duration(s24(c)) * time.Millisecond
				from += 3
			}

			tr.add(t.off+int64(from), p.to-from, t.dts+nano, cts, frame == frameKey)
		case packetEnd, packetMetadata:
		default:
			return errUnsupportedf("video packet type %d", pt)
		}
	}

	return nil
}

func (f *File) legacyVideo(t *tag, frame, codec int) error {
	if frame == frameCommand {
		return nil
	}

	tr, err := f.track(TagVideo, 0, codec, "")
	if err != nil {
		return err
	}

	if codec != VideoAVC && codec != VideoHEVC {
		tr.add(t.off+1, t.size-1, t.dts, 0, frame == frameKey)

		return nil
	}

	if t.size < 5 {
		return errInvalidf("tag at %d is short", t.off-11)
	}

	switch t.head[1] {
	case packetStart:
		c, err := f.bytes(t, 5, t.size)
		if err != nil {
			return err
		}

		tr.config(c)
	case packetCoded:
		cts := time.Duration(s24(t.head[2:5])) * time.Millisecond
		tr.add(t.off+5, t.size-5, t.dts, cts, frame == frameKey)
	case packetEnd:
	default:
		return errInvalidf("AVC packet type %d", t.head[1])
	}

	return nil
}

func (f *File) audio(t *tag) error {
	if t.size == 0 {
		return nil
	}

	b0 := int(t.head[0])
	format := b0 >> 4

	if format != SoundEx {
		return f.legacyAudio(t, format, b0)
	}

	pt := b0 & 15

	r := &reader{f: f, t: t, b: t.head, pos: 1}

	var nano time.Duration

	pt, err := r.modEx(pt, &nano)
	if err != nil {
		return err
	}

	multi := pt == audioMultitrack

	inner, parts, err := r.parts(multi)
	if err != nil {
		return err
	}

	if multi {
		pt = inner
	}

	for _, p := range parts {
		tr, err := f.track(TagAudio, p.id, SoundEx, p.fourcc)
		if err != nil {
			return err
		}

		switch pt {
		case packetStart:
			c, err := f.bytes(t, p.from, p.to)
			if err != nil {
				return err
			}

			tr.config(c)
		case packetCoded:
			tr.add(t.off+int64(p.from), p.to-p.from, t.dts+nano, 0, true)
		case packetEnd, audioMultichannel:
		default:
			return errUnsupportedf("audio packet type %d", pt)
		}
	}

	return nil
}

func (f *File) legacyAudio(t *tag, format, b0 int) error {
	tr, err := f.track(TagAudio, 0, format, "")
	if err != nil {
		return err
	}

	if tr.SampleRate == 0 && format != SoundAAC {
		tr.SampleRate = soundRates[b0>>2&3]
		tr.SampleBits = 8 << (b0 >> 1 & 1)
		tr.Channels = 1 + b0&1

		switch format {
		case SoundNellymoser16k, SoundSpeex:
			tr.SampleRate = 16000
		case SoundNellymoser8k, SoundALaw, SoundMuLaw, SoundMP38k:
			tr.SampleRate = 8000
		}
	}

	if format != SoundAAC {
		tr.add(t.off+1, t.size-1, t.dts, 0, true)

		return nil
	}

	if t.size < 2 {
		return errInvalidf("tag at %d is short", t.off-11)
	}

	switch t.head[1] {
	case 0:
		c, err := f.bytes(t, 2, t.size)
		if err != nil {
			return err
		}

		tr.config(c)
	case 1:
		tr.add(t.off+2, t.size-2, t.dts, 0, true)
	default:
		return errInvalidf("AAC packet type %d", t.head[1])
	}

	return nil
}

func (f *File) script(t *tag) error {
	if f.Metadata != nil {
		return nil
	}

	b, err := f.whole(t)
	if err != nil {
		return err
	}

	name, m, ok := parseScript(b)
	if !ok || name != "onMetaData" {
		return nil
	}

	f.Metadata = m

	return nil
}

func (f *File) finish(last time.Duration) {
	for _, t := range f.Tracks {
		for i := range t.samples {
			last = max(last, t.samples[i].dts+t.samples[i].cts)
		}
	}

	f.Duration = last

	if d, ok := f.Metadata["duration"].(float64); ok && d > 0 && d < math.MaxInt64/float64(time.Second) {
		f.Duration = time.Duration(d * float64(time.Second))
	}

	v := f.Video()
	if v == nil {
		return
	}

	if w, ok := f.Metadata["width"].(float64); ok && w > 0 && w < 1<<20 {
		v.Width = int(w)
	}

	if h, ok := f.Metadata["height"].(float64); ok && h > 0 && h < 1<<20 {
		v.Height = int(h)
	}
}
