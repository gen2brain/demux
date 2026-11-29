package avi

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func openFile(t *testing.T, path string) *File {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}

	return f
}

func TestFFprobe(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.avi")
	if len(files) == 0 {
		t.Fatal("no testdata")
	}
	for _, path := range files {
		f := openFile(t, path)
		ref, err := os.ReadFile(strings.TrimSuffix(path, ".avi") + ".packets")
		if err != nil {
			t.Fatal(err)
		}
		next := make([]int, len(f.Streams))
		for _, line := range strings.Split(strings.TrimSpace(string(ref)), "\n") {
			fields := strings.Split(line, ",")
			si, _ := strconv.Atoi(fields[0])
			size, _ := strconv.Atoi(fields[2])
			pos, _ := strconv.ParseInt(fields[3], 10, 64)
			s := f.Streams[si]
			for next[si] < s.Len() && s.Info(next[si]).Size == 0 {
				next[si]++
			}
			if next[si] >= s.Len() {
				t.Fatalf("%s: stream %d has %d samples, ffprobe more", path, si, s.Len())
			}
			smp := s.Info(next[si])
			if smp.Offset != pos || smp.Size != size || smp.Key != (fields[4][0] == 'K') {
				t.Errorf("%s: stream %d sample %d: offset %d size %d key %v, ffprobe pos %d size %d flags %s", path, si, next[si], smp.Offset, smp.Size, smp.Key, pos, size, fields[4])
			}
			if pts, err := strconv.ParseInt(fields[1], 10, 64); err == nil && pts != smp.Ticks {
				t.Errorf("%s: stream %d sample %d: ticks %d, ffprobe pts %d", path, si, next[si], smp.Ticks, pts)
			}
			next[si]++
		}
		for si, s := range f.Streams {
			for next[si] < s.Len() && s.Info(next[si]).Size == 0 {
				next[si]++
			}
			if next[si] != s.Len() {
				t.Errorf("%s: stream %d has %d samples, ffprobe %d", path, si, s.Len(), next[si])
			}
		}
		v := f.Video()
		if v == nil || v.Video == nil || v.Video.Width != 176 || v.Video.Height != 144 || f.Audio() == nil || f.Audio().Audio == nil {
			t.Fatalf("%s: streams %+v", path, f.Streams)
		}
		if d, _ := v.SampleTime(5); d != 200*time.Millisecond {
			t.Errorf("%s: video sample 5 at %v", path, d)
		}
		t.Logf("%s: video %s %dx%d, %d samples; audio tag %#x %d Hz, %d samples", path, v.Video.Compression, v.Video.Width, v.Video.Height, v.Len(), f.Audio().Audio.Tag, f.Audio().Audio.SampleRate, f.Audio().Len())
	}
}

type builder struct{ bytes.Buffer }

func (b *builder) u16(v uint16) { binary.Write(&b.Buffer, binary.LittleEndian, v) }
func (b *builder) u32(v uint32) { binary.Write(&b.Buffer, binary.LittleEndian, v) }
func (b *builder) u64(v uint64) { binary.Write(&b.Buffer, binary.LittleEndian, v) }

func (b *builder) chunk(id string, data []byte) int64 {
	p := int64(b.Len())
	b.WriteString(id)
	b.u32(uint32(len(data)))
	b.Write(data)
	if len(data)&1 != 0 {
		b.WriteByte(0)
	}

	return p
}

func (b *builder) list(id, form string, body func()) {
	p := b.Len()
	b.WriteString(id)
	b.u32(0)
	b.WriteString(form)
	body()
	binary.LittleEndian.PutUint32(b.Bytes()[p+4:], uint32(b.Len()-p-8))
}

func strl(typ string, scale, rate, sampleSize uint32, strf, indx []byte) func(*builder) {
	return func(b *builder) {
		b.list("LIST", "strl", func() {
			var h builder
			h.WriteString(typ)
			h.WriteString("XVID")
			h.u32(0)
			h.u32(0)
			h.u32(0)
			h.u32(scale)
			h.u32(rate)
			h.u32(0)
			h.u32(0)
			h.u32(0)
			h.u32(0)
			h.u32(sampleSize)
			h.u64(0)
			b.chunk("strh", h.Bytes())
			b.chunk("strf", strf)
			if indx != nil {
				b.chunk("indx", indx)
			}
		})
	}
}

func bitmap(extra string) []byte {
	var h builder
	h.u32(40)
	h.u32(64)
	h.u32(48)
	h.u16(1)
	h.u16(24)
	h.WriteString("XVID")
	for range 5 {
		h.u32(0)
	}
	h.WriteString(extra)

	return h.Bytes()
}

func wave() []byte {
	var h builder
	h.u16(1)
	h.u16(1)
	h.u32(8000)
	h.u32(16000)
	h.u16(2)
	h.u16(16)
	h.u16(0)

	return h.Bytes()
}

type chunkPos struct {
	stream int
	offset int64
	size   int
	key    bool
}

func header(b *builder, streams ...func(*builder)) {
	b.list("LIST", "hdrl", func() {
		var h builder
		h.u32(40000)
		for range 13 {
			h.u32(0)
		}
		b.chunk("avih", h.Bytes())
		for _, s := range streams {
			s(b)
		}
	})
}

func payload(stream, k int) (string, []byte) {
	kind := "dc"
	if stream == 1 {
		kind = "wb"
	}

	return "0" + strconv.Itoa(stream) + kind, bytes.Repeat([]byte{byte(10*stream + k)}, 3+k)
}

func movi(b *builder, chunks *[]chunkPos, n int, rec bool) int64 {
	var base int64
	b.list("LIST", "movi", func() {
		base = int64(b.Len()) - 4
		for k := range n {
			emit := func() {
				for st := range 2 {
					id, data := payload(st, k)
					p := b.chunk(id, data)
					*chunks = append(*chunks, chunkPos{st, p + 8, len(data), st == 1 || k%3 == 0})
				}
			}
			if rec {
				b.list("LIST", "rec ", emit)
			} else {
				emit()
			}
		}
	})

	return base
}

func idx1(b *builder, chunks []chunkPos, base int64) {
	var ix builder
	for _, c := range chunks {
		id, _ := payload(c.stream, 0)
		ix.WriteString(id)
		flags := uint32(0)
		if c.key {
			flags = 0x10
		}
		ix.u32(flags)
		ix.u32(uint32(c.offset - 8 - base))
		ix.u32(uint32(c.size))
	}
	b.chunk("idx1", ix.Bytes())
}

func check(t *testing.T, name string, data []byte, want []chunkPos, allKey bool) {
	t.Helper()
	f, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	next := make([]int, len(f.Streams))
	for _, c := range want {
		s := f.Streams[c.stream]
		if next[c.stream] >= s.Len() {
			t.Fatalf("%s: stream %d has only %d samples", name, c.stream, s.Len())
		}
		smp, err := s.Sample(next[c.stream])
		if err != nil {
			t.Fatal(err)
		}
		_, payloadData := payload(c.stream, next[c.stream])
		key := c.key || allKey
		if smp.Offset != c.offset || smp.Size != c.size || smp.Key != key || !bytes.Equal(smp.Data, payloadData) {
			t.Errorf("%s: stream %d sample %d: %+v, want offset %d size %d key %v", name, c.stream, next[c.stream], smp, c.offset, c.size, key)
		}
		next[c.stream]++
	}
	for i, s := range f.Streams {
		if next[i] != s.Len() {
			t.Errorf("%s: stream %d has %d samples, want %d", name, i, s.Len(), next[i])
		}
	}
}

func build(n int, rec, absolute, withIdx1 bool) ([]byte, []chunkPos) {
	var b builder
	var chunks []chunkPos
	b.list("RIFF", "AVI ", func() {
		header(&b, strl("vids", 1, 25, 0, bitmap("VOL"), nil), strl("auds", 1, 8000, 2, wave(), nil))
		b.chunk("JUNK", make([]byte, 7))
		base := movi(&b, &chunks, n, rec)
		if absolute {
			base = 0
		}
		if withIdx1 {
			idx1(&b, chunks, base)
		}
	})

	return b.Bytes(), chunks
}

func TestIdx1(t *testing.T) {
	data, chunks := build(6, false, false, true)
	check(t, "relative", data, chunks, false)
	data, chunks = build(6, false, true, true)
	check(t, "absolute", data, chunks, false)
	data, chunks = build(6, true, false, true)
	check(t, "rec", data, chunks, false)
}

func TestScan(t *testing.T) {
	data, chunks := build(6, false, false, false)
	check(t, "scan", data, chunks, true)
	data, chunks = build(6, true, false, false)
	check(t, "scan rec", data, chunks, true)
	data, chunks = build(6, false, false, true)
	cut := chunks[7].offset + int64(chunks[7].size) - 2
	check(t, "truncated", data[:cut], chunks[:7], true)
}

func TestScanResync(t *testing.T) {
	var b builder
	var chunks []chunkPos
	b.list("RIFF", "AVI ", func() {
		header(&b, strl("vids", 1, 25, 0, bitmap(""), nil), strl("auds", 1, 8000, 2, wave(), nil))
		b.list("LIST", "movi", func() {
			for k := range 4 {
				for st := range 2 {
					id, data := payload(st, k)
					p := int64(b.Len())
					b.WriteString(id)
					b.u32(uint32(len(data)))
					b.Write(data)
					chunks = append(chunks, chunkPos{st, p + 8, len(data), true})
				}
				b.WriteString("garbage!")
			}
		})
	})
	check(t, "unpadded and garbage", b.Bytes(), chunks, true)
}

func TestOpenDML(t *testing.T) {
	var b builder
	var chunks []chunkPos
	const n = 5
	superAt := map[int]int{}
	b.list("RIFF", "AVI ", func() {
		var super builder
		super.u16(4)
		super.WriteByte(0)
		super.WriteByte(0)
		super.u32(2)
		super.WriteString("00dc")
		super.Write(make([]byte, 12))
		super.Write(make([]byte, 32))
		header(&b, strl("vids", 1, 25, 0, bitmap(""), super.Bytes()), strl("auds", 1, 8000, 2, wave(), nil))
		superAt[0] = bytes.Index(b.Bytes(), super.Bytes()) + 24
		base := movi(&b, &chunks, n, false)
		idx1(&b, chunks, base)
	})
	first := len(chunks)
	var stdIndex [2][]byte
	var stdPos [2]int64
	b.list("RIFF", "AVIX", func() {
		b.list("LIST", "movi", func() {
			for k := n; k < 2*n; k++ {
				for st := range 2 {
					id, data := payload(st, k)
					p := b.chunk(id, data)
					chunks = append(chunks, chunkPos{st, p + 8, len(data), st == 1 || k%3 == 0})
				}
			}
		})
	})
	data := b.Bytes()
	scanned := append([]chunkPos(nil), chunks...)
	for i := first; i < len(scanned); i++ {
		scanned[i].key = true
	}
	check(t, "avix without indx", data, scanned, false)

	var video [2][]chunkPos
	for i, c := range chunks {
		if c.stream == 0 {
			video[min(i/first, 1)] = append(video[min(i/first, 1)], c)
		}
	}
	var out builder
	out.Write(data)
	for seg := range 2 {
		var std builder
		std.u16(2)
		std.WriteByte(0)
		std.WriteByte(1)
		std.u32(uint32(len(video[seg])))
		std.WriteString("00dc")
		base := video[seg][0].offset - 100
		std.u64(uint64(base))
		std.u32(0)
		for _, c := range video[seg] {
			size := uint32(c.size)
			if !c.key {
				size |= 1 << 31
			}
			std.u32(uint32(c.offset - base))
			std.u32(size)
		}
		stdPos[seg] = out.chunk("ix00", std.Bytes())
		stdIndex[seg] = std.Bytes()
	}
	full := out.Bytes()
	for seg := range 2 {
		e := full[superAt[0]+16*seg:]
		binary.LittleEndian.PutUint64(e, uint64(stdPos[seg]))
		binary.LittleEndian.PutUint32(e[8:], uint32(len(stdIndex[seg])+8))
		binary.LittleEndian.PutUint32(e[12:], uint32(len(video[seg])))
	}
	f, err := Open(bytes.NewReader(full), int64(len(full)))
	if err != nil {
		t.Fatal(err)
	}
	v := f.Streams[0]
	if v.Len() != 2*n {
		t.Fatalf("indx: %d video samples, want %d", v.Len(), 2*n)
	}
	for k, c := range append(video[0], video[1]...) {
		smp, err := v.Sample(k)
		if err != nil || smp.Offset != c.offset || smp.Size != c.size || smp.Key != c.key {
			t.Errorf("indx sample %d: %+v %v, want %+v", k, smp, err, c)
		}
	}
	if a := f.Streams[1]; a.Len() != 2*n {
		t.Errorf("audio from idx1 and scan: %d samples, want %d", a.Len(), 2*n)
	}
}

func TestTiming(t *testing.T) {
	data, _ := build(6, false, false, true)
	f, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	v, a := f.Video(), f.Audio()
	if d, key := v.SampleTime(3); d != 120*time.Millisecond || !key {
		t.Errorf("video sample 3: %v %v", d, key)
	}
	var bytesBefore int
	for k := range 4 {
		bytesBefore += a.Info(k).Size
	}
	if got, want := a.Info(4).Ticks, int64(bytesBefore/2); got != want {
		t.Errorf("audio ticks %d, want %d", got, want)
	}
	if string(v.Video.Extra) != "VOL" {
		t.Errorf("extra %q", v.Video.Extra)
	}
	if _, config, _ := v.SampleData(0, nil); string(config) != "VOL" {
		t.Errorf("config %q", config)
	}
}

func FuzzOpen(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.avi")
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data[:min(len(data), 16384)])
	}
	for _, b := range [][]byte{func() []byte { d, _ := build(4, true, false, false); return d }(), func() []byte { d, _ := build(4, false, true, true); return d }()} {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		file, err := Open(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return
		}
		for _, s := range file.Streams {
			for i := range min(s.Len(), 64) {
				s.SampleTime(i)
				s.Sample(i)
			}
		}
	})
}
