package mkv

import (
	"bytes"
	"errors"
	"fmt"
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

	var files []string

	for _, pattern := range []string{"*.mkv", "*.webm"} {
		m, err := filepath.Glob(filepath.Join("testdata", pattern))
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

		lines = append(lines, fmt.Sprintf("%d,%d,%d,%s", p.track, p.s.PTS.Milliseconds(), p.s.Size, flag))
	}

	return lines
}

func ffprobePackets(t *testing.T, path string) []string {
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "packet=stream_index,pts,size,flags",
		"-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}

	var lines []string

	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(l, ",")
		if len(f) < 4 {
			continue
		}

		lines = append(lines, fmt.Sprintf("%s,%s,%s,%s", f[0], f[1], f[2], f[3][:1]))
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
			want := ffprobePackets(t, path)
			compareLines(t, packetLines(openFile(t, path)), want)

			if os.Getenv("MKV_UPDATE") != "" && !t.Failed() {
				out := strings.TrimSuffix(path, filepath.Ext(path)) + ".packets"
				if err := os.WriteFile(out, []byte(strings.Join(want, "\n")+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestTracks(t *testing.T) {
	f := openFile(t, filepath.Join("testdata", "audio_video.mkv"))

	if len(f.Tracks) != 2 || f.Tracks[0].Type != 2 || f.Tracks[0].Codec != "A_FLAC" ||
		f.Tracks[1].Type != 1 || f.Tracks[1].Codec != "V_MPEG4/ISO/AVC" {
		t.Fatalf("tracks %+v", f.Tracks)
	}

	if v := f.Video(); v != f.Tracks[1] || v.Width != 64 || v.Height != 48 || len(v.CodecPrivate) == 0 {
		t.Fatalf("video track %+v", v)
	}

	if f.Track(f.Tracks[0].Number) != f.Tracks[0] || f.DocType != "matroska" || f.Duration <= 0 {
		t.Fatalf("file %q, %v", f.DocType, f.Duration)
	}

	w := openFile(t, filepath.Join("testdata", "opus.webm"))

	if w.DocType != "webm" || w.Video() != nil || w.Audio() != w.Tracks[0] || w.Tracks[0].Codec != "A_OPUS" {
		t.Fatalf("webm %q, tracks %+v", w.DocType, w.Tracks)
	}
}

func idBytes(id uint32) []byte {
	switch {
	case id >= 1<<24:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 1<<16:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	case id >= 1<<8:
		return []byte{byte(id >> 8), byte(id)}
	}

	return []byte{byte(id)}
}

func el(id uint32, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	n := uint64(len(body))

	b := idBytes(id)
	b = append(b, 0x01, byte(n>>48), byte(n>>40), byte(n>>32), byte(n>>24), byte(n>>16), byte(n>>8), byte(n))

	return append(b, body...)
}

func unknown(id uint32, parts ...[]byte) []byte {
	return append(append(idBytes(id), 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff), bytes.Join(parts, nil)...)
}

func uintEl(id uint32, v uint64) []byte {
	return el(id, []byte{byte(v >> 56), byte(v >> 48), byte(v >> 40), byte(v >> 32), byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

func header(doc string) []byte {
	return el(idEBML, el(idDocType, []byte(doc)))
}

func trackEntry(num uint64, extra ...[]byte) []byte {
	return el(idTrackEntry, append([][]byte{uintEl(idTrackNumber, num), uintEl(idTrackType, 1), el(idCodecID, []byte("V_TEST"))}, extra...)...)
}

func simpleBlock(track byte, rel int16, flags byte, payload ...[]byte) []byte {
	return el(idSimpleBlock, []byte{0x80 | track, byte(rel >> 8), byte(rel), flags}, bytes.Join(payload, nil))
}

func frameSizes(t *testing.T, f *File, num uint64) ([]int, []bool, []time.Duration) {
	t.Helper()

	tr := f.Track(num)

	var (
		sizes []int
		keys  []bool
		times []time.Duration
	)

	for i := range tr.Len() {
		s, err := tr.Sample(i)
		if err != nil {
			t.Fatal(err)
		}

		if len(s.Data) != s.Size {
			t.Fatalf("frame %d: %d bytes read of %d", i, len(s.Data), s.Size)
		}

		sizes = append(sizes, s.Size)
		keys = append(keys, s.Key)
		times = append(times, s.PTS)
	}

	return sizes, keys, times
}

func TestLacingAndGroups(t *testing.T) {
	frame := func(n int, v byte) []byte { return bytes.Repeat([]byte{v}, n) }

	cluster := el(idCluster,
		uintEl(idTimestamp, 100),
		simpleBlock(1, 0, 0x80, frame(3, 1)),
		simpleBlock(1, 10, 0x02, []byte{2, 255, 5, 3}, frame(260, 2), frame(3, 3), frame(4, 4)),
		simpleBlock(1, 20, 0x06, []byte{2, 0x82, 0xc2}, frame(2, 5), frame(5, 6), frame(1, 7)),
		simpleBlock(1, 30, 0x84, []byte{1}, frame(4, 8), frame(4, 9)),
		el(idBlockGroup, el(idBlock, []byte{0x81, 0, 40, 0}, frame(6, 10))),
		el(idBlockGroup, el(idBlock, []byte{0x81, 0, 50, 0}, frame(7, 11)), uintEl(idReference, 1)),
		simpleBlock(2, 0, 0x80, frame(9, 12)),
	)

	file := slices.Concat(header("matroska"), unknown(idSegment,
		el(idInfo, uintEl(idTimestampScal, 1000000)),
		el(idTracks, trackEntry(1, uintEl(idDefaultDur, 2000000)), trackEntry(2)),
		cluster))

	f, err := openBytes(file)
	if err != nil {
		t.Fatal(err)
	}

	sizes, keys, times := frameSizes(t, f, 1)

	wantSizes := []int{3, 260, 3, 4, 2, 5, 1, 4, 4, 6, 7}
	wantKeys := []bool{true, false, false, false, false, false, false, true, true, true, false}
	ms := func(v ...int) []time.Duration {
		var out []time.Duration
		for _, x := range v {
			out = append(out, time.Duration(x)*time.Millisecond)
		}

		return out
	}
	wantTimes := ms(100, 110, 112, 114, 120, 122, 124, 130, 132, 140, 150)

	if !slices.Equal(sizes, wantSizes) || !slices.Equal(keys, wantKeys) || !slices.Equal(times, wantTimes) {
		t.Fatalf("sizes %v keys %v times %v, want %v %v %v", sizes, keys, times, wantSizes, wantKeys, wantTimes)
	}

	tr := f.Track(1)
	for i, v := range []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11} {
		s, _ := tr.Sample(i)
		if !bytes.Equal(s.Data, frame(s.Size, v)) {
			t.Fatalf("frame %d holds %v", i, s.Data[:min(len(s.Data), 8)])
		}
	}

	if n := f.Track(2).Len(); n != 1 {
		t.Fatalf("track 2 has %d frames", n)
	}
}

func TestHeaderStripping(t *testing.T) {
	enc := el(idEncodings, el(idEncoding, el(idCompression, uintEl(idCompAlgo, 3), el(idCompSettings, []byte{0, 0, 0, 1}))))

	file := slices.Concat(header("matroska"), el(idSegment,
		el(idTracks, trackEntry(1, enc)),
		el(idCluster, uintEl(idTimestamp, 0), simpleBlock(1, 0, 0x80, []byte{0x65, 1, 2}))))

	f, err := openBytes(file)
	if err != nil {
		t.Fatal(err)
	}

	s, err := f.Track(1).Sample(0)
	if err != nil || !bytes.Equal(s.Data, []byte{0, 0, 0, 1, 0x65, 1, 2}) || s.Size != 7 {
		t.Fatalf("frame %v (%d bytes), %v", s.Data, s.Size, err)
	}
}

func TestUnknownSizes(t *testing.T) {
	file := slices.Concat(header("webm"), unknown(idSegment,
		el(idTracks, trackEntry(1)),
		unknown(idCluster, uintEl(idTimestamp, 0), simpleBlock(1, 0, 0x80, []byte{1}), simpleBlock(1, 5, 0, []byte{2, 2})),
		unknown(idCluster, uintEl(idTimestamp, 10), simpleBlock(1, 0, 0x80, []byte{3, 3, 3})),
		el(idCues),
		unknown(idCluster, uintEl(idTimestamp, 20), simpleBlock(1, 0, 0, []byte{4, 4, 4, 4}))))

	f, err := openBytes(file)
	if err != nil {
		t.Fatal(err)
	}

	sizes, keys, times := frameSizes(t, f, 1)

	if !slices.Equal(sizes, []int{1, 2, 3, 4}) || !slices.Equal(keys, []bool{true, false, true, false}) ||
		!slices.Equal(times, []time.Duration{0, 5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond}) {
		t.Fatalf("sizes %v keys %v times %v", sizes, keys, times)
	}

	if f.DocType != "webm" {
		t.Fatalf("doc type %q", f.DocType)
	}
}

func TestRefusals(t *testing.T) {
	block := el(idCluster, uintEl(idTimestamp, 0), simpleBlock(1, 0, 0x80, []byte{1}))
	zlib := el(idEncodings, el(idEncoding, el(idCompression, uintEl(idCompAlgo, 0))))
	encrypted := el(idEncodings, el(idEncoding, uintEl(idEncType, 1)))

	withTrack := func(track []byte) []byte {
		return slices.Concat(header("matroska"), el(idSegment, el(idTracks, track)))
	}

	cases := []struct {
		name string
		file []byte
		want error
	}{
		{"no EBML header", el(idSegment), ErrInvalid},
		{"another document type", slices.Concat(header("dvd"), el(idSegment)), ErrUnsupported},
		{"no segment", header("matroska"), ErrInvalid},
		{"no tracks", slices.Concat(header("matroska"), el(idSegment, el(idInfo))), ErrInvalid},
		{"a cluster before the tracks", slices.Concat(header("matroska"), el(idSegment, block, el(idTracks, trackEntry(1)))), ErrInvalid},
		{"zlib frames", withTrack(trackEntry(1, zlib)), ErrUnsupported},
		{"encrypted frames", withTrack(trackEntry(1, encrypted)), ErrUnsupported},
		{"two tracks numbered 1", slices.Concat(header("matroska"), el(idSegment, el(idTracks, trackEntry(1), trackEntry(1)))), ErrInvalid},
		{"a zero timestamp scale", slices.Concat(header("matroska"), el(idSegment, el(idInfo, uintEl(idTimestampScal, 0)),
			el(idTracks, trackEntry(1)))), ErrInvalid},
		{"a timestamp past the range of a duration", slices.Concat(header("matroska"), el(idSegment, el(idTracks, trackEntry(1)),
			el(idCluster, uintEl(idTimestamp, 1<<62), simpleBlock(1, 0, 0x80, []byte{1})))), ErrInvalid},
		{"a fixed lace that does not divide", slices.Concat(header("matroska"), el(idSegment, el(idTracks, trackEntry(1)),
			el(idCluster, simpleBlock(1, 0, 0x84, []byte{1, 1, 2, 3})))), ErrInvalid},
		{"Xiph lace sizes past the block", slices.Concat(header("matroska"), el(idSegment, el(idTracks, trackEntry(1)),
			el(idCluster, simpleBlock(1, 0, 0x82, []byte{1, 200, 1, 2})))), ErrInvalid},
	}

	for _, c := range cases {
		if _, err := openBytes(c.file); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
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
			if _, err := t.Sample(i); err != nil {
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
