package flv

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

func testFiles(t testing.TB) []string {
	t.Helper()

	files, err := filepath.Glob(filepath.Join("testdata", "*.flv"))
	if err != nil || len(files) == 0 {
		t.Fatal("no testdata files")
	}

	sort.Strings(files)

	return files
}

func openBytes(data []byte) (*File, error) {
	return Open(bytes.NewReader(data), int64(len(data)))
}

func openFile(t testing.TB, path string) *File {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	f, err := openBytes(data)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}

	return f
}

func packetLines(f *File) []string {
	type packet struct {
		track int
		s     Sample
	}

	var all []packet

	for i, t := range f.Tracks {
		for k := range t.Len() {
			all = append(all, packet{i, t.Info(k)})
		}
	}

	sort.SliceStable(all, func(a, b int) bool { return all[a].s.Offset < all[b].s.Offset })

	var lines []string

	for _, p := range all {
		flag := "_"
		if p.s.Key {
			flag = "K"
		}

		lines = append(lines, fmt.Sprintf("%d,%d,%d,%d,%s", p.track, p.s.PTS.Milliseconds(), p.s.DTS.Milliseconds(), p.s.Size, flag))
	}

	return lines
}

func ffprobePackets(t *testing.T, path string) []string {
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "packet=stream_index,pts,dts,size,pos,flags",
		"-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}

	var lines []string

	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, ",")
		if len(f) < 6 || f[4] == "N/A" {
			continue
		}

		lines = append(lines, fmt.Sprintf("%s,%s,%s,%s,%s", f[0], f[1], f[2], f[3], f[5][:1]))
	}

	return lines
}

func golden(t *testing.T, path string) []string {
	t.Helper()

	b, err := os.ReadFile(strings.TrimSuffix(path, filepath.Ext(path)) + ".packets")
	if err != nil {
		t.Fatal(err)
	}

	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func compareLines(t *testing.T, got, want []string) {
	t.Helper()

	for i := range max(len(got), len(want)) {
		g, w := "(none)", "(none)"
		if i < len(got) {
			g = got[i]
		}

		if i < len(want) {
			w = want[i]
		}

		if g != w {
			t.Fatalf("packet %d: %s, want %s", i, g, w)
		}
	}
}

func TestPackets(t *testing.T) {
	for _, path := range testFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			compareLines(t, packetLines(openFile(t, path)), golden(t, path))
		})
	}
}

func TestAgainstFFprobe(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not on PATH")
	}

	for _, path := range testFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			codecs, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", path).Output()
			if err != nil {
				t.Fatalf("ffprobe: %v", err)
			}

			if strings.Contains(string(codecs), "unknown") {
				t.Skip("this ffprobe does not know the codec")
			}

			want := ffprobePackets(t, path)
			compareLines(t, packetLines(openFile(t, path)), want)

			if os.Getenv("FLV_UPDATE") != "" && !t.Failed() {
				out := strings.TrimSuffix(path, filepath.Ext(path)) + ".packets"
				if err := os.WriteFile(out, []byte(strings.Join(want, "\n")+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestTracks(t *testing.T) {
	cases := []struct {
		file   string
		typ    int
		codec  int
		fourcc string
		config bool
		rate   int
	}{
		{"h264_aac.flv", TagVideo, VideoAVC, "", true, 0},
		{"h264_aac.flv", TagAudio, SoundAAC, "", true, 0},
		{"flv1_mp3.flv", TagVideo, VideoH263, "", false, 0},
		{"flv1_mp3.flv", TagAudio, SoundMP3, "", false, 44100},
		{"flv1_nelly.flv", TagAudio, SoundNellymoser, "", false, 22050},
		{"speex.flv", TagAudio, SoundSpeex, "", false, 16000},
		{"alaw.flv", TagAudio, SoundALaw, "", false, 8000},
		{"hevc.flv", TagVideo, 0, "hvc1", true, 0},
		{"av1.flv", TagVideo, 0, "av01", true, 0},
		{"vp9.flv", TagVideo, 0, "vp09", true, 0},
		{"flac.flv", TagAudio, SoundEx, "fLaC", true, 0},
		{"opus.flv", TagAudio, SoundEx, "Opus", true, 0},
		{"ac3.flv", TagAudio, SoundEx, "ac-3", false, 0},
	}

	for _, c := range cases {
		f := openFile(t, filepath.Join("testdata", c.file))

		tr := f.Audio()
		if c.typ == TagVideo {
			tr = f.Video()
		}

		if tr == nil || tr.Type != c.typ || tr.CodecID != c.codec || tr.FourCC != c.fourcc ||
			(len(tr.Configs) > 0) != c.config || tr.SampleRate != c.rate {
			t.Errorf("%s: track %+v", c.file, tr)
		}
	}

	f := openFile(t, filepath.Join("testdata", "h264_aac.flv"))

	if v := f.Video(); v.Width != 64 || v.Height != 48 || f.Version != 1 || f.Duration != 480*time.Millisecond {
		t.Errorf("video %dx%d, version %d, duration %v", v.Width, v.Height, f.Version, f.Duration)
	}

	if f.Metadata["encoder"] == nil {
		t.Errorf("metadata %v", f.Metadata)
	}

	data, config, err := f.Video().SampleData(0, nil)
	if err != nil || len(data) != f.Video().Info(0).Size || !bytes.Equal(config, f.Video().Configs[0]) || config[0] != 1 {
		t.Errorf("first video sample %d bytes, config %x: %v", len(data), config, err)
	}
}

func be24(v int) []byte {
	return []byte{byte(v >> 16), byte(v >> 8), byte(v)}
}

func flvTag(typ byte, ms uint32, body ...[]byte) []byte {
	b := bytes.Join(body, nil)
	t := append([]byte{typ}, be24(len(b))...)
	t = append(t, byte(ms>>16), byte(ms>>8), byte(ms), byte(ms>>24), 0, 0, 0)
	t = append(t, b...)

	return binary.BigEndian.AppendUint32(t, uint32(len(b)+11))
}

func flvFile(tags ...[]byte) []byte {
	return slices.Concat([]byte{'F', 'L', 'V', 1, 5, 0, 0, 0, 9, 0, 0, 0, 0}, bytes.Join(tags, nil))
}

type want struct {
	track     int
	dts, pts  time.Duration
	data      string
	key       bool
	config    int
	codec, cc string
}

func check(t *testing.T, f *File, wants []want) {
	t.Helper()

	var got []want

	type at struct {
		track int
		s     Sample
	}

	var all []at

	for i, tr := range f.Tracks {
		for k := range tr.Len() {
			s, err := tr.Sample(k)
			if err != nil {
				t.Fatal(err)
			}

			all = append(all, at{i, s})
		}
	}

	sort.SliceStable(all, func(a, b int) bool { return all[a].s.Offset < all[b].s.Offset })

	for _, a := range all {
		tr := f.Tracks[a.track]
		got = append(got, want{a.track, a.s.DTS, a.s.PTS, string(a.s.Data), a.s.Key, a.s.Config, fmt.Sprint(tr.CodecID), tr.FourCC})
	}

	if len(got) != len(wants) {
		t.Fatalf("samples %+v, want %+v", got, wants)
	}

	for i := range got {
		if got[i] != wants[i] {
			t.Fatalf("sample %d: %+v, want %+v", i, got[i], wants[i])
		}
	}
}

const ms = time.Millisecond

func TestLegacyHEVCAndConfigs(t *testing.T) {
	f, err := openBytes(flvFile(
		flvTag(9, 0, []byte{0x1c, 0, 0, 0, 0}, []byte("A")),
		flvTag(9, 0, []byte{0x1c, 1, 0, 0, 40}, []byte("k")),
		flvTag(9, 40, []byte{0x2c, 1, 0xff, 0xff, 0xd8}, []byte("p")),
		flvTag(9, 40, []byte{0x1c, 0, 0, 0, 0}, []byte("B")),
		flvTag(9, 80, []byte{0x1c, 1, 0, 0, 0}, []byte("q")),
		flvTag(9, 80, []byte{0x1c, 0, 0, 0, 0}, []byte("A")),
		flvTag(9, 120, []byte{0x5c, 0}),
		flvTag(9, 120, []byte{0x1c, 1, 0, 0, 0}, []byte("r")),
		flvTag(9, 160, []byte{0x1c, 2, 0, 0, 0}),
	))
	if err != nil {
		t.Fatal(err)
	}

	check(t, f, []want{
		{0, 0, 40 * ms, "k", true, 0, "12", ""},
		{0, 40 * ms, 0, "p", false, 0, "12", ""},
		{0, 80 * ms, 80 * ms, "q", true, 1, "12", ""},
		{0, 120 * ms, 120 * ms, "r", true, 0, "12", ""},
	})

	if v := f.Video(); len(v.Configs) != 2 || string(v.Configs[0]) != "A" || string(v.Configs[1]) != "B" || f.Duration != 160*ms {
		t.Fatalf("configs %q, duration %v", v.Configs, f.Duration)
	}
}

func TestEnhanced(t *testing.T) {
	modEx := []byte{0xa7, 2, 0x0f, 0x42, 0x3f, 0x01}

	f, err := openBytes(flvFile(
		flvTag(9, 0, []byte{0x90}, []byte("hvc1"), []byte("C")),
		flvTag(9, 0, []byte{0xd4}, []byte("hvc1"), []byte{2, 0, 0}),
		flvTag(9, 0, []byte{0x91}, []byte("hvc1"), be24(40), []byte("k")),
		flvTag(9, 40, []byte{0xa3}, []byte("hvc1"), []byte("x")),
		flvTag(9, 80, modEx, []byte("hvc1"), be24(0), []byte("m")),
		flvTag(9, 80, []byte{0xd1, 9}),
		flvTag(8, 0, []byte{0x90}, []byte("Opus"), []byte("H")),
		flvTag(8, 0, []byte{0x94}, []byte("Opus"), []byte{0, 2}),
		flvTag(8, 20, []byte{0x91}, []byte("Opus"), []byte("o")),
		flvTag(8, 40, []byte{0x97, 2, 0, 0, 5, 0x01}, []byte("Opus"), []byte("n")),
		flvTag(8, 60, []byte{0x92}, []byte("Opus")),
	))
	if err != nil {
		t.Fatal(err)
	}

	check(t, f, []want{
		{0, 0, 40 * ms, "k", true, 0, "0", "hvc1"},
		{0, 40 * ms, 40 * ms, "x", false, 0, "0", "hvc1"},
		{0, 80*ms + 999999, 80*ms + 999999, "m", false, 0, "0", "hvc1"},
		{1, 20 * ms, 20 * ms, "o", true, 0, "9", "Opus"},
		{1, 40*ms + 5, 40*ms + 5, "n", true, 0, "9", "Opus"},
	})
}

func TestMultitrack(t *testing.T) {
	f, err := openBytes(flvFile(
		flvTag(9, 0, []byte{0x96, 0x01}, []byte("av01"), []byte{1}, []byte("one")),
		flvTag(9, 0, []byte{0x96, 0x13}, []byte("av01"), []byte{2}, be24(2), []byte("aa"), []byte{3}, be24(3), []byte("bbb")),
		flvTag(9, 40, []byte{0xa6, 0x21}, []byte("hvc1"), []byte{4}, be24(5), be24(0x10), []byte("hh"), []byte("vp09"), []byte{5}, be24(1), []byte("v")),
		flvTag(8, 0, []byte{0x95, 0x11}, []byte("Opus"), []byte{1}, be24(1), []byte("p"), []byte{2}, be24(0), []byte{3}, be24(2), []byte("qq")),
	))
	if err != nil {
		t.Fatal(err)
	}

	check(t, f, []want{
		{0, 0, 0, "one", true, -1, "0", "av01"},
		{1, 0, 0, "aa", true, -1, "0", "av01"},
		{2, 0, 0, "bbb", true, -1, "0", "av01"},
		{3, 40 * ms, 56 * ms, "hh", false, -1, "0", "hvc1"},
		{4, 40 * ms, 40 * ms, "v", false, -1, "0", "vp09"},
		{5, 0, 0, "p", true, -1, "9", "Opus"},
		{7, 0, 0, "qq", true, -1, "9", "Opus"},
	})

	if f.Tracks[2].ID != 3 || f.Tracks[4].ID != 5 || f.Tracks[6].Len() != 0 || f.Tracks[7].ID != 3 || f.Tracks[7].Type != TagAudio {
		t.Fatalf("track IDs %+v", f.Tracks)
	}

	if _, err := openBytes(flvFile(flvTag(9, 0, []byte{0x96, 0x11}, []byte("av01"), []byte{1}, be24(9), []byte("x")))); !errors.Is(err, ErrInvalid) {
		t.Errorf("a track past its tag: %v", err)
	}
}

func amfString(s string) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...)
}

func amfNumber(v float64) []byte {
	return binary.BigEndian.AppendUint64([]byte{0}, math.Float64bits(v))
}

func TestMetadata(t *testing.T) {
	meta := slices.Concat([]byte{2}, amfString("onMetaData"), []byte{8, 0, 0, 0, 5},
		amfString("duration"), amfNumber(2.5),
		amfString("width"), amfNumber(320),
		amfString("height"), amfNumber(240),
		amfString("list"), []byte{10, 0, 0, 0, 3}, amfNumber(1), []byte{1, 1}, []byte{5},
		amfString("when"), []byte{11}, binary.BigEndian.AppendUint64(nil, math.Float64bits(86400000)), []byte{0, 0},
		amfString("nested"), []byte{3}, amfString("name"), []byte{2}, amfString("x"), []byte{0, 0, 9},
		[]byte{0, 0, 9})

	f, err := openBytes(flvFile(flvTag(18, 0, meta), flvTag(9, 0, []byte{0x22}, []byte("x"))))
	if err != nil {
		t.Fatal(err)
	}

	list, _ := f.Metadata["list"].([]any)
	nested, _ := f.Metadata["nested"].(map[string]any)

	if f.Duration != 2500*ms || f.Video().Width != 320 || f.Video().Height != 240 || len(list) != 3 || list[1] != true ||
		list[2] != nil || nested["name"] != "x" || f.Metadata["when"] != time.Unix(86400, 0).UTC() {
		t.Fatalf("metadata %v, duration %v, video %+v", f.Metadata, f.Duration, f.Video())
	}

	deep := slices.Concat([]byte{2}, amfString("onMetaData"), bytes.Repeat([]byte{10, 0, 0, 0, 1}, 100))

	f, err = openBytes(flvFile(flvTag(18, 0, deep)))
	if err != nil || f.Metadata != nil {
		t.Fatalf("deeply nested metadata: %v, %v", f.Metadata, err)
	}
}

func TestRefusals(t *testing.T) {
	cases := []struct {
		name string
		file []byte
		want error
	}{
		{"no header", []byte("FLV"), ErrInvalid},
		{"not FLV", []byte("FLX\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"), ErrInvalid},
		{"a header past the file", []byte("FLV\x01\x05\x00\x00\x01\x00"), ErrInvalid},
		{"an encrypted tag", flvFile(flvTag(0x29, 0, []byte{0x22, 1})), ErrUnsupported},
		{"a short AVC tag", flvFile(flvTag(9, 0, []byte{0x17, 1})), ErrInvalid},
		{"an unknown AVC packet type", flvFile(flvTag(9, 0, []byte{0x17, 3, 0, 0, 0})), ErrInvalid},
		{"a short AAC tag", flvFile(flvTag(8, 0, []byte{0xaf})), ErrInvalid},
		{"a short FourCC", flvFile(flvTag(9, 0, []byte{0x91, 'h'})), ErrInvalid},
		{"an unknown enhanced packet type", flvFile(flvTag(9, 0, []byte{0x98}, []byte("av01"))), ErrUnsupported},
		{"a codec change", flvFile(flvTag(9, 0, []byte{0x22, 1}), flvTag(9, 40, []byte{0x91}, []byte("av01"), []byte{1})), ErrUnsupported},
		{"a ModEx past its tag", flvFile(flvTag(9, 0, []byte{0x97, 40, 1})), ErrInvalid},
	}

	for _, c := range cases {
		if _, err := openBytes(c.file); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}

	whole := flvFile(flvTag(9, 0, []byte{0x22}, []byte("ab")), flvTag(9, 40, []byte{0x22}, []byte("cd")))

	f, err := openBytes(whole[:len(whole)-6])
	if err != nil || f.Video().Len() != 1 {
		t.Fatalf("a truncated last tag: %v", err)
	}

	if _, err := f.Video().ReadSample(1, nil); err == nil {
		t.Fatal("reading past the last sample")
	}
}

func TestResync(t *testing.T) {
	a := flvTag(9, 0, []byte{0x22}, []byte("aa"))
	b := flvTag(9, 40, []byte{0x22}, []byte("bbbbbb"))
	c := flvTag(9, 80, []byte{0x22}, []byte("cc"))

	short := slices.Clone(b)
	short[3] = 3

	f, err := openBytes(flvFile(a, short, []byte{0x7a, 0xe3, 0xe2, 0x4e, 9, 0, 0}, c))
	if err != nil {
		t.Fatal(err)
	}

	check(t, f, []want{
		{0, 0, 0, "aa", false, -1, "2", ""},
		{0, 80 * ms, 80 * ms, "cc", false, -1, "2", ""},
	})

	var broken [][]byte

	for _, tag := range [][]byte{a, b, c} {
		tag = slices.Clone(tag)
		binary.BigEndian.PutUint32(tag[len(tag)-4:], uint32(len(tag)-15))
		broken = append(broken, tag)
	}

	f, err = openBytes(flvFile(broken...))
	if err != nil {
		t.Fatal(err)
	}

	if f.Video().Len() != 3 {
		t.Fatalf("%d samples from tags whose sizes leave out the header, want 3", f.Video().Len())
	}

	f, err = openBytes(flvFile(bytes.Repeat([]byte{0xff}, 40), a, c))
	if err != nil || f.Video().Len() != 2 {
		t.Fatalf("junk before the first tag: %v", err)
	}
}

func TestTruncated(t *testing.T) {
	for _, path := range testFiles(t) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		for n := 0; n < len(data); n += 1 + n/40 {
			exercise(data[:n])
		}
	}
}

func exercise(data []byte) {
	f, err := openBytes(data)
	if err != nil {
		return
	}

	for _, t := range f.Tracks {
		for i := range t.Len() {
			if _, _, err := t.SampleData(i, nil); err != nil {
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
