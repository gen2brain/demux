package ivf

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

	files, err := filepath.Glob(filepath.Join("testdata", "*.ivf"))
	if err != nil || len(files) == 0 {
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
	var lines []string

	t := f.Video()
	for i := range t.Len() {
		s := t.Info(i)

		flag := "_"
		if s.Key {
			flag = "K"
		}

		lines = append(lines, fmt.Sprintf("0,%d,%d,%d,%s", s.Timestamp, s.Timestamp, s.Size, flag))
	}

	return lines
}

func ffprobePackets(t *testing.T, path string) []string {
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "packet=stream_index,pts,dts,size,flags",
		"-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}

	var lines []string

	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, ",")
		if len(f) < 5 {
			continue
		}

		lines = append(lines, fmt.Sprintf("%s,%s,%s,%s,%s", f[0], f[1], f[2], f[3], f[4][:1]))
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
			f, _ := openFile(t, path)
			compareLines(t, packetLines(f), golden(t, path))
		})
	}
}

func TestAgainstFFprobe(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not on PATH")
	}

	for _, path := range testFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			want := ffprobePackets(t, path)

			f, _ := openFile(t, path)
			compareLines(t, packetLines(f), want)

			data, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-map", "0:v", "-c", "copy", "-f", "rawvideo", "-").Output()
			if err != nil {
				t.Fatalf("ffmpeg: %v", err)
			}

			var got []byte
			for s, err := range f.Video().Samples() {
				if err != nil {
					t.Fatal(err)
				}

				got = append(got, s.Data...)
			}

			if !bytes.Equal(got, data) {
				t.Errorf("frame data: %d bytes, ffmpeg %d", len(got), len(data))
			}

			if os.Getenv("IVF_UPDATE") != "" && !t.Failed() {
				out := strings.TrimSuffix(path, filepath.Ext(path)) + ".packets"
				if err := os.WriteFile(out, []byte(strings.Join(want, "\n")+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestHeader(t *testing.T) {
	for _, c := range []struct {
		name   string
		fourcc string
		rate   uint32
		pts5   time.Duration
	}{
		{"av1.ivf", "AV01", 24, 5 * time.Second / 24},
		{"vp8.ivf", "VP80", 25, 200 * time.Millisecond},
		{"vp9.ivf", "VP90", 30, 5 * time.Second / 30},
	} {
		f, _ := openFile(t, filepath.Join("testdata", c.name))

		if f.FourCC != c.fourcc || f.Width != 96 || f.Height != 64 || f.Rate != c.rate || f.Scale != 1 {
			t.Errorf("%s: %s %dx%d %d/%d", c.name, f.FourCC, f.Width, f.Height, f.Scale, f.Rate)
		}

		v := f.Video()
		if v.Len() != 12 || v.FourCC != c.fourcc {
			t.Fatalf("%s: %d frames", c.name, v.Len())
		}

		if pts, key := v.SampleTime(5); pts != c.pts5 || !key {
			t.Errorf("%s: frame 5 at %v key %v, want %v key", c.name, pts, key, c.pts5)
		}

		data, config, err := v.SampleData(1, make([]byte, 0, 1<<16))
		if err != nil || config != nil || len(data) != v.Info(1).Size {
			t.Errorf("%s: SampleData %d bytes, config %v, %v", c.name, len(data), config, err)
		}
	}
}

func TestDuration(t *testing.T) {
	f := &File{}
	if d := f.Duration(30); d != time.Second {
		t.Errorf("no time base: %v", d)
	}

	f.Rate, f.Scale = 90000, 3003
	if d := f.Duration(90000); d != 3003*time.Second {
		t.Errorf("1001/30000: %v", d)
	}
}

func TestRefusals(t *testing.T) {
	_, data := openFile(t, filepath.Join("testdata", "vp8.ivf"))

	mod := func(fn func(b []byte)) []byte {
		b := bytes.Clone(data)
		fn(b)

		return b
	}

	for _, c := range []struct {
		name string
		data []byte
		want error
	}{
		{"short", data[:20], ErrInvalid},
		{"magic", mod(func(b []byte) { b[0] = 'X' }), ErrInvalid},
		{"version", mod(func(b []byte) { binary.LittleEndian.PutUint16(b[4:], 1) }), ErrUnsupported},
		{"header size", mod(func(b []byte) { binary.LittleEndian.PutUint16(b[6:], 16) }), ErrInvalid},
	} {
		if _, err := openBytes(c.data); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

func TestTruncated(t *testing.T) {
	f, data := openFile(t, filepath.Join("testdata", "vp9.ivf"))
	last := f.Video().Info(f.Video().Len() - 1)

	for _, cut := range []int64{last.Offset + int64(last.Size) - 1, last.Offset, last.Offset - 5} {
		g, err := openBytes(data[:cut])
		if err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}

		if n := g.Video().Len(); n != f.Video().Len()-1 {
			t.Errorf("cut at %d: %d frames, want %d", cut, n, f.Video().Len()-1)
		}
	}

	g, err := openBytes(data[:fileHeaderSize])
	if err != nil || g.Video().Len() != 0 {
		t.Errorf("header only: %v, %d frames", err, g.Video().Len())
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
		g, err := openBytes(data)
		if err != nil {
			return
		}

		for s, err := range g.Video().Samples() {
			if err != nil {
				break
			}

			_, _ = s, g.Video().Info(0)
		}
	})
}

func TestKey(t *testing.T) {
	obu := func(typ byte, payload ...byte) []byte {
		return append([]byte{typ<<3 | 2, byte(len(payload))}, payload...)
	}

	seq := obu(1, 0x00)
	still := obu(1, 0x08)

	for _, c := range []struct {
		name   string
		fourcc string
		data   []byte
		want   bool
	}{
		{"av1 key", "AV01", append(append([]byte{}, seq...), obu(6, 0x10)...), true},
		{"av1 inter after a sequence header", "AV01", append(append([]byte{}, seq...), obu(6, 0x30)...), false},
		{"av1 show existing", "AV01", append(append([]byte{}, seq...), obu(3, 0x80)...), false},
		{"av1 no sequence header", "AV01", obu(6, 0x10), false},
		{"av1 reduced still picture", "AV01", append(append([]byte{}, still...), obu(6, 0xff)...), true},
		{"av1 unsized", "AV01", []byte{6 << 3, 0x10}, false},
		{"vp9 key", "VP90", []byte{0x80}, true},
		{"vp9 inter", "VP90", []byte{0x84}, false},
		{"vp9 show existing", "VP90", []byte{0x88}, false},
		{"vp9 profile 3 key", "VP90", []byte{0xb0}, true},
		{"vp9 profile 3 inter", "VP90", []byte{0xb2}, false},
		{"vp9 bad marker", "VP90", []byte{0x00}, false},
		{"vp8 key", "VP80", []byte{0x10}, true},
		{"vp8 inter", "VP80", []byte{0x11}, false},
		{"other codec", "H264", []byte{0x00}, false},
	} {
		reduced := false
		if got := key(c.fourcc, c.data, &reduced); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
