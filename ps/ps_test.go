package ps

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testFiles(t testing.TB) []string {
	t.Helper()

	var files []string
	for _, ext := range []string{"*.mpg", "*.vob"} {
		m, err := filepath.Glob(filepath.Join("testdata", ext))
		if err != nil {
			t.Fatal(err)
		}

		files = append(files, m...)
	}

	if len(files) == 0 {
		t.Fatal("no testdata files")
	}

	sort.Strings(files)

	return files
}

func openBytes(data []byte) (*File, error) {
	return Open(bytes.NewReader(data), int64(len(data)))
}

func openFile(t testing.TB, path string) (*File, []byte) {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	f, err := openBytes(data)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}

	return f, data
}

func packetLines(f *File) []string {
	type packet struct {
		id int
		s  Sample
	}

	var all []packet

	for _, st := range f.Streams {
		for i := range st.Len() {
			all = append(all, packet{st.ID, st.Info(i)})
		}
	}

	sort.SliceStable(all, func(a, b int) bool { return all[a].s.Offset < all[b].s.Offset })

	var lines []string
	for _, p := range all {
		lines = append(lines, fmt.Sprintf("%#x,%d,%d,%d", p.id, p.s.PTS, p.s.DTS, p.s.Size))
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

func payload(t *testing.T, st *Stream, strip int) []byte {
	t.Helper()

	var b []byte
	for s, err := range st.Samples() {
		if err != nil {
			t.Fatal(err)
		}

		b = append(b, s.Data[min(strip, len(s.Data)):]...)
	}

	return b
}

func TestPackets(t *testing.T) {
	for _, path := range testFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			f, _ := openFile(t, path)
			compareLines(t, packetLines(f), golden(t, path))
		})
	}
}

func TestAgainstFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not on PATH")
	}

	for _, path := range testFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			f, _ := openFile(t, path)

			out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=id,codec_name,start_pts",
				"-of", "csv=p=0", path).Output()
			if err != nil {
				t.Fatalf("ffprobe: %v", err)
			}

			streams := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(streams) != len(f.Streams) {
				t.Fatalf("%d streams, ffprobe %d", len(f.Streams), len(streams))
			}

			for _, line := range streams {
				fields := strings.Split(line, ",")
				codec, idText, startText := fields[0], fields[1], fields[2]

				ffID, err := strconv.ParseInt(idText, 0, 32)
				if err != nil {
					t.Fatal(err)
				}

				id, strip := int(ffID&0xff), 0
				if ffID < 0x100 {
					id, strip = PrivateStream1, 4
				}

				st := f.first(id, id)
				if st == nil {
					t.Fatalf("no stream %#x", id)
				}

				format := map[string]string{"mpeg1video": "rawvideo", "mpeg2video": "rawvideo", "mp2": "mp2", "ac3": "ac3"}[codec]
				if format == "" {
					t.Fatalf("stream %#x: codec %s", ffID, codec)
				}

				want, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-map", fmt.Sprintf("0:i:%#x", ffID),
					"-c", "copy", "-f", format, "-").Output()
				if err != nil {
					t.Fatalf("ffmpeg %#x: %v", ffID, err)
				}

				if got := payload(t, st, strip); !bytes.Equal(got, want) {
					t.Errorf("stream %#x: %d bytes, ffmpeg %d", ffID, len(got), len(want))
				}

				start, err := strconv.ParseInt(startText, 10, 64)
				if err != nil {
					t.Fatal(err)
				}

				first := int64(NoTime)
				for i := range st.Len() {
					if p := st.Info(i).PTS; p != NoTime {
						first = p
						break
					}
				}

				if first != start {
					t.Errorf("stream %#x starts at %d, ffprobe %d", ffID, first, start)
				}
			}

			if os.Getenv("PS_UPDATE") != "" && !t.Failed() {
				out := strings.TrimSuffix(path, filepath.Ext(path)) + ".packets"
				if err := os.WriteFile(out, []byte(strings.Join(packetLines(f), "\n")+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestFiles(t *testing.T) {
	for _, c := range []struct {
		name  string
		mpeg2 bool
		ids   []int
	}{
		{"ac3.vob", true, []int{VideoFirst, PrivateStream1}},
		{"mpeg1.mpg", false, []int{VideoFirst, AudioFirst}},
		{"mpeg2.mpg", true, []int{VideoFirst, AudioFirst}},
	} {
		f, _ := openFile(t, filepath.Join("testdata", c.name))

		if f.MPEG2 != c.mpeg2 {
			t.Errorf("%s: MPEG2 %v", c.name, f.MPEG2)
		}

		var ids []int
		for _, st := range f.Streams {
			ids = append(ids, st.ID)
		}

		if fmt.Sprint(ids) != fmt.Sprint(c.ids) {
			t.Errorf("%s: streams %#x, want %#x", c.name, ids, c.ids)
		}

		if f.Video() == nil || f.Video().ID != VideoFirst {
			t.Errorf("%s: no video", c.name)
		}

		if a := f.Audio(); (a != nil) != (c.ids[1] == AudioFirst) {
			t.Errorf("%s: audio %v", c.name, a)
		}

		for _, st := range f.Streams {
			var prev time.Duration

			for i := range st.Len() {
				d, key := st.SampleTime(i)
				if d < 0 || d < prev && st.ID != VideoFirst {
					t.Errorf("%s %#x: packet %d at %v after %v", c.name, st.ID, i, d, prev)
				}

				if key != (st.ID == AudioFirst) {
					t.Errorf("%s %#x: key %v", c.name, st.ID, key)
				}

				prev = d
			}

			data, config, err := st.SampleData(0, nil)
			if err != nil || config != nil || len(data) != st.Info(0).Size {
				t.Errorf("%s %#x: SampleData %d bytes, %v", c.name, st.ID, len(data), err)
			}
		}

		if d := f.Duration(f.Start + 45000); d != 500*time.Millisecond {
			t.Errorf("%s: Duration %v", c.name, d)
		}
	}
}

func TestRefusals(t *testing.T) {
	for _, data := range [][]byte{nil, {0, 0, 1}, {0, 0, 1, 0xb3, 0}, []byte("RIFF....AVI ")} {
		if _, err := openBytes(data); !errors.Is(err, ErrInvalid) {
			t.Errorf("% x: %v", data, err)
		}
	}
}

func TestResync(t *testing.T) {
	f, data := openFile(t, filepath.Join("testdata", "mpeg2.mpg"))
	want := packetLines(f)

	v := f.Video().Info(3)
	at := int64(bytes.LastIndex(data[:v.Offset], []byte{0, 0, 1, VideoFirst}))

	garbage := []byte{0, 0, 1, 0x00, 1, 2, 3, 0, 0, 0xff, 0x42}
	spliced := append(append(append([]byte{}, data[:at]...), garbage...), data[at:]...)

	g, err := openBytes(spliced)
	if err != nil {
		t.Fatal(err)
	}

	got := packetLines(g)
	if strings.Join(got, ";") != strings.Join(want, ";") {
		t.Errorf("after garbage: %d packets, want %d", len(got), len(want))
	}

	broken := bytes.Clone(data)
	broken[at+6] = 0x00

	g, err = openBytes(broken)
	if err != nil {
		t.Fatal(err)
	}

	if n, w := g.Video().Len(), f.Video().Len(); n != w-1 {
		t.Errorf("broken header: %d video packets, want %d", n, w-1)
	}

	if g.Audio().Len() != f.Audio().Len() {
		t.Errorf("broken header: %d audio packets, want %d", g.Audio().Len(), f.Audio().Len())
	}
}

func TestTruncated(t *testing.T) {
	f, data := openFile(t, filepath.Join("testdata", "mpeg1.mpg"))

	var last Sample
	var lastStream *Stream

	for _, st := range f.Streams {
		if s := st.Info(st.Len() - 1); s.Offset > last.Offset {
			last, lastStream = s, st
		}
	}

	g, err := openBytes(data[:last.Offset+int64(last.Size)-1])
	if err != nil {
		t.Fatal(err)
	}

	total := func(f *File) int {
		n := 0
		for _, st := range f.Streams {
			n += st.Len()
		}

		return n
	}

	if total(g) != total(f)-1 {
		t.Errorf("%d packets, want %d", total(g), total(f)-1)
	}

	if g.first(lastStream.ID, lastStream.ID).Len() != lastStream.Len()-1 {
		t.Errorf("the truncated packet is still indexed")
	}
}

func FuzzOpen(f *testing.F) {
	for _, path := range testFiles(f) {
		data, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}

		f.Add(data[:min(len(data), 8192)])
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		g, err := openBytes(data)
		if err != nil {
			return
		}

		for _, st := range g.Streams {
			for i := range st.Len() {
				s := st.Info(i)
				if s.Offset < 0 || s.Offset+int64(s.Size) > int64(len(data)) {
					t.Fatalf("packet %d of %#x outside the file", i, st.ID)
				}

				st.SampleTime(i)
			}
		}
	})
}

func ts(prefix byte, t int64) []byte {
	return []byte{prefix<<4 | byte(t>>29)&0x0e | 1, byte(t >> 22), byte(t>>14) | 1, byte(t >> 7), byte(t<<1) | 1}
}

func pes(id byte, header, body []byte) []byte {
	n := len(header) + len(body)

	return append(append([]byte{0, 0, 1, id, byte(n >> 8), byte(n)}, header...), body...)
}

func TestHeaders(t *testing.T) {
	mpeg1Pack := []byte{0, 0, 1, packStart, 0x21, 0, 1, 0, 1, 0x80, 0, 1}
	mpeg2Pack := []byte{0, 0, 1, packStart, 0x44, 0, 4, 0, 4, 1, 0, 0, 3, 0xfb, 0xff, 0xff, 0xff}

	var file []byte
	file = append(file, mpeg2Pack...)
	file = append(file, pes(AudioFirst, append([]byte{0x80, 0x80, 5}, ts(2, 9000)...), []byte("first"))...)
	file = append(file, pes(VideoFirst, append(append([]byte{0x80, 0xc0, 12}, ts(3, 18000)...), append(ts(1, 15000), 0xff, 0xff)...), []byte("second"))...)
	file = append(file, mpeg1Pack...)
	file = append(file, pes(AudioFirst, append([]byte{0xff, 0xff, 0x40, 0x20}, ts(2, 27000)...), []byte("third"))...)
	file = append(file, pes(VideoFirst, append([]byte{0x40, 0x20}, append(ts(3, 36000), ts(1, 33000)...)...), []byte("fourth"))...)
	file = append(file, pes(AudioFirst, []byte{0xff, 0x0f}, []byte("fifth"))...)
	file = append(file, 0, 0, 1, endCode)

	f, err := openBytes(file)
	if err != nil {
		t.Fatal(err)
	}

	if !f.MPEG2 || f.Start != 9000 {
		t.Errorf("MPEG2 %v, start %d", f.MPEG2, f.Start)
	}

	want := []string{"0xc0,9000,-1,5", "0xe0,18000,15000,6", "0xc0,27000,-1,5", "0xe0,36000,33000,6", "0xc0,-1,-1,5"}
	compareLines(t, packetLines(f), want)

	var names []string
	for _, st := range []*Stream{f.Audio(), f.Video()} {
		for s, err := range st.Samples() {
			if err != nil {
				t.Fatal(err)
			}

			names = append(names, string(s.Data))
		}
	}

	if strings.Join(names, " ") != "first third fifth second fourth" {
		t.Errorf("payloads %q", names)
	}

	if d, _ := f.Audio().SampleTime(2); d != 200*time.Millisecond {
		t.Errorf("a packet without PTS takes the last one's time: %v", d)
	}
}
