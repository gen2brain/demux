package mp4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func testFiles(t testing.TB) []string {
	t.Helper()

	files, err := filepath.Glob(filepath.Join("testdata", "*.mp4"))
	if err != nil || len(files) == 0 {
		t.Fatal("no testdata files")
	}

	sort.Strings(files)

	return files
}

func open(t testing.TB, path string) *File {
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

func packetLines(f *File) []string {
	var lines []string

	for i, t := range f.Tracks {
		for k := range t.Len() {
			s := t.Info(k)

			key := "_"
			if s.Key {
				key = "K"
			}

			lines = append(lines, fmt.Sprintf("%d,%d,%d,%d,%d,%d,%s", i, s.PTS, s.DTS, s.Duration, s.Size, s.Offset, key))
		}
	}

	return lines
}

func ffprobePackets(t *testing.T, path string) []string {
	t.Helper()

	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries",
		"packet=stream_index,pts,dts,duration,size,pos,flags", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatal(err)
	}

	var lines []string

	for line := range strings.Lines(string(out)) {
		f := strings.Split(strings.TrimSpace(line), ",")
		if len(f) < 7 {
			continue
		}

		lines = append(lines, strings.Join([]string{f[0], f[1], f[2], f[3], f[4], f[5], f[6][:1]}, ","))
	}

	sort.SliceStable(lines, func(i, j int) bool { return lines[i][0] < lines[j][0] })

	return lines
}

func withoutDuration(lines []string) []string {
	out := make([]string, len(lines))

	for i, line := range lines {
		f := strings.Split(line, ",")
		if len(f) > 3 {
			f[3] = ""
		}

		out[i] = strings.Join(f, ",")
	}

	return out
}

func golden(t *testing.T, path, ext string) []string {
	t.Helper()

	b, err := os.ReadFile(strings.TrimSuffix(path, ".mp4") + ext)
	if err != nil {
		t.Fatal(err)
	}

	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func compareLines(t *testing.T, what string, got, want []string) {
	t.Helper()

	if len(got) != len(want) {
		t.Errorf("%s: %d lines, want %d", what, len(got), len(want))
	}

	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			t.Errorf("%s line %d: %s, want %s", what, i, got[i], want[i])

			return
		}
	}
}

func TestPackets(t *testing.T) {
	for _, path := range testFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			compareLines(t, "packets", packetLines(open(t, path)), golden(t, path, ".packets"))
		})
	}
}

func TestAgainstFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not on PATH")
	}

	update := os.Getenv("MP4_UPDATE") != ""

	for _, path := range testFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			packets := ffprobePackets(t, path)
			compareLines(t, "packets", withoutDuration(packetLines(open(t, path))), withoutDuration(packets))

			if !update || t.Failed() {
				return
			}

			if err := os.WriteFile(strings.TrimSuffix(path, ".mp4")+".packets", []byte(strings.Join(packets, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTruncated(t *testing.T) {
	for _, path := range testFiles(t) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		for n := 0; n < len(data); n += 37 {
			exercise(data[:n])
		}
	}
}

func exercise(data []byte) {
	f, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return
	}

	for _, t := range f.Tracks {
		for k := range t.Len() {
			if _, err := t.Sample(k); err != nil {
				break
			}
		}
	}
}

func FuzzOpen(f *testing.F) {
	for _, path := range testFiles(f) {
		data, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}

		f.Add(data)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		exercise(data)
	})
}

func box(typ string, parts ...[]byte) []byte {
	payload := bytes.Join(parts, nil)

	b := binary.BigEndian.AppendUint32(nil, uint32(8+len(payload)))

	return append(append(b, typ...), payload...)
}

func u32s(v ...uint32) []byte {
	var b []byte
	for _, x := range v {
		b = binary.BigEndian.AppendUint32(b, x)
	}

	return b
}

func u16s(v ...uint16) []byte {
	var b []byte
	for _, x := range v {
		b = binary.BigEndian.AppendUint16(b, x)
	}

	return b
}

func visualEntry(typ string, children ...[]byte) []byte {
	head := append(make([]byte, 6), u16s(1)...)
	head = append(head, make([]byte, 16)...)
	head = append(head, u16s(64, 48)...)
	head = append(head, make([]byte, 50)...)

	return box(typ, append([]byte{}, append(head, bytes.Join(children, nil)...)...))
}

func trak(id uint32, dref []byte, entry []byte, tables ...[]byte) []byte {
	return box("trak",
		box("tkhd", u32s(0, 0, 0, id)),
		box("mdia",
			box("mdhd", u32s(0, 0, 0, 1000, 0), u16s(0x15c7, 0)),
			box("hdlr", u32s(0, 0), []byte("vide")),
			box("minf",
				box("dinf", dref),
				box("stbl", append([][]byte{box("stsd", u32s(0, 1), entry)}, tables...)...))))
}

func selfDref() []byte {
	return box("dref", u32s(0, 1), box("url ", u32s(1)))
}

func openBytes(t *testing.T, b []byte) (*File, error) {
	t.Helper()

	return Open(bytes.NewReader(b), int64(len(b)))
}

func TestCompactSizesAndLargeOffsets(t *testing.T) {
	build := func(at uint64) []byte {
		return box("moov",
			box("mvhd", u32s(0, 0, 0, 1000, 0)),
			trak(1, selfDref(), visualEntry("mp4v"),
				box("stts", u32s(0, 1, 3, 40)),
				box("ctts", u32s(1<<24, 2, 1, 80, 2, 0xffffffd8)),
				box("stsc", u32s(0, 1, 1, 3, 1)),
				box("stz2", u32s(0), []byte{0, 0, 0, 4}, u32s(3), []byte{0x23, 0x50}),
				box("co64", u32s(0, 1, uint32(at>>32), uint32(at))),
				box("stss", u32s(0, 1, 1))))
	}

	at := uint64(len(build(0)) + 8)
	file := append(build(at), box("mdat", []byte("cdefghij"))...)

	f, err := openBytes(t, file)
	if err != nil {
		t.Fatal(err)
	}

	tr := f.Tracks[0]
	if tr.Len() != 3 || tr.Language != "eng" {
		t.Fatalf("%d samples, language %q", tr.Len(), tr.Language)
	}

	want := []struct {
		data     string
		dts, pts int64
		key      bool
	}{
		{"cd", 0, 80, true},
		{"efg", 40, 0, false},
	}

	for i, w := range want {
		s, err := tr.Sample(i)
		if err != nil {
			t.Fatal(err)
		}

		if string(s.Data) != w.data || s.DTS != w.dts || s.PTS != w.pts || s.Key != w.key {
			t.Errorf("sample %d: %q dts %d pts %d key %v, want %+v", i, s.Data, s.DTS, s.PTS, s.Key, w)
		}
	}

	if s := tr.Info(2); s.PTS != 40 || s.Size != 5 {
		t.Errorf("sample 2: pts %d size %d", s.PTS, s.Size)
	}

	if _, err := tr.Sample(2); !errors.Is(err, ErrInvalid) {
		t.Errorf("sample 2 runs past the end of the file: %v", err)
	}
}

func TestRefusals(t *testing.T) {
	tables := [][]byte{
		box("stts", u32s(0, 1, 1, 40)),
		box("stsc", u32s(0, 1, 1, 1, 1)),
		box("stsz", u32s(0, 4, 1)),
		box("stco", u32s(0, 1, 8)),
	}

	external := box("dref", u32s(0, 1), box("url ", u32s(0), []byte("x.mp4\x00")))

	file := append(box("mdat", []byte("data")), box("moov", trak(1, external, visualEntry("mp4v"), tables...))...)

	f, err := openBytes(t, file)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.Tracks[0].Sample(0); !errors.Is(err, ErrUnsupported) {
		t.Errorf("an external data reference: %v", err)
	}

	if _, err := openBytes(t, box("ftyp", []byte("isom"), u32s(0))); !errors.Is(err, ErrInvalid) {
		t.Errorf("no movie box: %v", err)
	}
}

func TestFragmentBaseOffsets(t *testing.T) {
	init := box("moov",
		box("mvhd", u32s(0, 0, 0, 1000, 0)),
		trak(1, selfDref(), visualEntry("mp4v"),
			box("stts", u32s(0, 0)), box("stsc", u32s(0, 0)), box("stsz", u32s(0, 0, 0)), box("stco", u32s(0, 0))),
		box("mvex", box("trex", u32s(0, 1, 1, 40, 2, 0x10000))))

	moof := func(off uint32) []byte {
		return box("moof", box("mfhd", u32s(0, 1)),
			box("traf", box("tfhd", u32s(0, 1)), box("trun", u32s(0x5, 1, off, 0))),
			box("traf", box("tfhd", u32s(0, 1)), box("trun", u32s(0x4, 2, 0))))
	}

	off := uint32(len(moof(0)) + 8)
	file := append(append(append([]byte{}, init...), moof(off)...), box("mdat", []byte("AABBCC"))...)

	f, err := openBytes(t, file)
	if err != nil {
		t.Fatal(err)
	}

	tr := f.Tracks[0]
	if tr.Len() != 3 {
		t.Fatalf("%d samples, want 3", tr.Len())
	}

	for i, want := range []string{"AA", "BB", "CC"} {
		s, err := tr.Sample(i)
		if err != nil {
			t.Fatal(err)
		}

		if string(s.Data) != want || s.DTS != int64(40*i) || s.Key != (i < 2) {
			t.Errorf("sample %d: %q dts %d key %v", i, s.Data, s.DTS, s.Key)
		}
	}
}

func TestTime(t *testing.T) {
	cases := []struct {
		ticks int64
		scale uint32
		want  time.Duration
	}{
		{512, 12800, 40 * time.Millisecond},
		{-1024, 12800, -80 * time.Millisecond},
		{1 << 62, 1, time.Duration(1<<63 - 1)},
		{-1 << 62, 1, time.Duration(-1 << 63)},
		{5, 0, 0},
	}

	for _, c := range cases {
		if got := ticksToDuration(c.ticks, c.scale); got != c.want {
			t.Errorf("%d at %d: %v, want %v", c.ticks, c.scale, got, c.want)
		}
	}
}

func soundTrak(id uint32, entry []byte, tables ...[]byte) []byte {
	return box("trak",
		box("tkhd", u32s(0, 0, 0, id)),
		box("mdia",
			box("mdhd", u32s(0, 0, 0, 48000, 0), u16s(0, 0)),
			box("hdlr", u32s(0, 0), []byte("soun")),
			box("minf",
				box("dinf", selfDref()),
				box("stbl", append([][]byte{box("stsd", u32s(0, 1), entry)}, tables...)...))))
}

func emptyTables() [][]byte {
	return [][]byte{box("stts", u32s(0, 0)), box("stsc", u32s(0, 0)), box("stsz", u32s(0, 0, 0)), box("stco", u32s(0, 0))}
}

func TestSampleCountBoundedByFile(t *testing.T) {
	huge := box("moov", trak(1, selfDref(), visualEntry("mp4v"),
		box("stts", u32s(0, 1, 1<<23, 1)),
		box("stsc", u32s(0, 1, 1, 1<<23, 1)),
		box("stsz", u32s(0, 1, 1<<23)),
		box("stco", u32s(0, 1, 0))))

	if _, err := openBytes(t, huge); !errors.Is(err, ErrInvalid) {
		t.Errorf("8M one-byte samples in a %d-byte file: %v", len(huge), err)
	}

	init := box("moov", trak(1, selfDref(), visualEntry("mp4v"), emptyTables()...),
		box("mvex", box("trex", u32s(0, 1, 1, 40, 1, 0))))
	frag := append(init, box("moof", box("traf", box("tfhd", u32s(0x20000, 1)), box("trun", u32s(0, 1<<23))))...)

	if _, err := openBytes(t, frag); !errors.Is(err, ErrInvalid) {
		t.Errorf("a field-less run of 8M samples: %v", err)
	}

	f := &File{budget: 10}
	if err := f.take(&Track{}, 6); err != nil {
		t.Fatal(err)
	}

	if err := f.take(&Track{}, 5); !errors.Is(err, ErrUnsupported) {
		t.Errorf("past the file's sample budget: %v", err)
	}
}

func TestQuickTimeSound(t *testing.T) {
	entry := box("lpcm", make([]byte, 6), u16s(1), u16s(2, 0), u32s(0), u16s(3, 16, 0xfffe, 0), u32s(1<<16),
		u32s(72), u32s(0x40e77000, 0), u32s(2), make([]byte, 20))

	f, err := openBytes(t, box("moov", soundTrak(1, entry, emptyTables()...)))
	if err != nil {
		t.Fatal(err)
	}

	if e := f.Tracks[0].Entries[0]; e.Channels != 2 || e.SampleRate != 48000 {
		t.Errorf("version 2 sound entry: %d channels at %d Hz", e.Channels, e.SampleRate)
	}
}

func TestEncryptedAndDescriptionCount(t *testing.T) {
	tables := [][]byte{
		box("stts", u32s(0, 1, 1, 40)),
		box("stsc", u32s(0, 1, 1, 1, 1)),
		box("stsz", u32s(0, 4, 1)),
		box("stco", u32s(0, 1, 8)),
	}

	f, err := openBytes(t, append(box("mdat", []byte("data")), box("moov", trak(1, selfDref(), visualEntry("encv"), tables...))...))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.Tracks[0].Sample(0); !errors.Is(err, ErrUnsupported) {
		t.Errorf("reading an encrypted sample: %v", err)
	}

	many := trak(1, selfDref(), visualEntry("mp4v"), tables...)
	at := bytes.Index(many, []byte("stsd")) + 8
	binary.BigEndian.PutUint32(many[at:], 1<<20)

	if _, err := openBytes(t, append(box("mdat", []byte("data")), box("moov", many)...)); !errors.Is(err, ErrInvalid) {
		t.Errorf("a million sample descriptions: %v", err)
	}

	broken := append(append([][]byte{}, tables...), append(u32s(64), "stss"...))

	if _, err := openBytes(t, box("moov", trak(1, selfDref(), visualEntry("mp4v"), broken...))); !errors.Is(err, ErrInvalid) {
		t.Errorf("a sample table whose last box overruns it: %v", err)
	}
}

func TestBoxSizesAndFragmentTiming(t *testing.T) {
	init := box("moov",
		box("mvhd", u32s(0, 0, 0, 1000, 0)),
		trak(1, selfDref(), visualEntry("mp4v"), emptyTables()...),
		box("mvex", box("trex", u32s(0, 1, 1, 40, 2, 0))))

	uuid := box("uuid", make([]byte, 16), []byte("ignored"))

	mdat := append(u32s(1), "mdat"...)
	mdat = binary.BigEndian.AppendUint64(mdat, 16+4)
	mdat = append(mdat, "AABB"...)

	head := append(append(append([]byte{}, init...), uuid...), mdat...)
	payload := uint64(len(head) - 4)
	moofAt := uint64(len(head))

	tfdt := box("tfdt", u32s(1<<24, 0, 1000))
	moof := box("moof",
		box("traf", box("tfhd", u32s(0x20000, 1)), tfdt, box("trun", u32s(0x1, 1, uint32(int32(payload)-int32(moofAt))))),
		box("traf", box("tfhd", u32s(0x1, 1), u32s(uint32(payload>>32), uint32(payload+2))), box("trun", u32s(0, 1))))
	binary.BigEndian.PutUint32(moof, 0)

	f, err := openBytes(t, append(head, moof...))
	if err != nil {
		t.Fatal(err)
	}

	tr := f.Tracks[0]
	if tr.Len() != 2 {
		t.Fatalf("%d samples, want 2", tr.Len())
	}

	for i, want := range []string{"AA", "BB"} {
		s, err := tr.Sample(i)
		if err != nil {
			t.Fatal(err)
		}

		if string(s.Data) != want || s.DTS != int64(1000+40*i) {
			t.Errorf("sample %d: %q dts %d", i, s.Data, s.DTS)
		}
	}
}

func TestEditShift(t *testing.T) {
	tables := [][]byte{
		box("stts", u32s(0, 1, 2, 40)),
		box("ctts", u32s(0, 1, 2, 80)),
		box("stsc", u32s(0, 1, 1, 2, 1)),
		box("stsz", u32s(0, 1, 2)),
		box("stco", u32s(0, 1, 8)),
	}

	edits := box("edts", box("elst", u32s(0, 2, 250, 0xffffffff, 1<<16, 1000, 80, 1<<16)))

	tk := trak(1, selfDref(), visualEntry("mp4v"), tables...)
	tk = box("trak", append(tk[8:], edits...))

	f, err := openBytes(t, append(box("mdat", []byte("AB")), box("moov", box("mvhd", u32s(0, 0, 0, 500, 0)), tk)...))
	if err != nil {
		t.Fatal(err)
	}

	for i, want := range [][2]int64{{420, 500}, {460, 540}} {
		if s := f.Tracks[0].Info(i); s.DTS != want[0] || s.PTS != want[1] {
			t.Errorf("sample %d: dts %d pts %d, want %v", i, s.DTS, s.PTS, want)
		}
	}

	overflow := box("edts", box("elst", u32s(1<<24, 2), u32s(0xffffffff, 0xffffffff, 0xffffffff, 0xffffffff, 1<<16),
		u32s(0xffffffff, 0xffffffff, 0xffffffff, 0xffffffff, 1<<16)))
	tk = box("trak", append(trak(1, selfDref(), visualEntry("mp4v"), tables...)[8:], overflow...))

	if _, err := openBytes(t, append(box("mdat", []byte("AB")), box("moov", tk)...)); !errors.Is(err, ErrInvalid) {
		t.Errorf("an edit list longer than 2^64: %v", err)
	}
}

func TestVideoAndAudio(t *testing.T) {
	f := open(t, filepath.Join("testdata", "hevc_aac.mp4"))

	if v := f.Video(); v == nil || v.Handler != "vide" || v.Codec != "hev1" || v.Width != 64 || v.Height != 48 {
		t.Fatalf("video track %+v", v)
	}

	if a := f.Audio(); a == nil || a.Handler != "soun" || a.Codec != "mp4a" || a.Entries[0].ConfigType != "esds" {
		t.Fatalf("audio track %+v", a)
	}

	empty, err := openBytes(t, box("moov", box("mvhd", u32s(0, 0, 0, 1000, 0))))
	if err != nil {
		t.Fatal(err)
	}

	if empty.Video() != nil || empty.Audio() != nil || empty.Video().Len() != 0 {
		t.Fatal("tracks in a file without any")
	}

	for range empty.Video().Samples() {
		t.Fatal("a sample of a missing track")
	}
}
