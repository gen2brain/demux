package mkv

import (
	"io"
	"math"
	"time"
)

// Open indexes the file r of the given size.
func Open(r io.ReaderAt, size int64) (*File, error) {
	f := &File{src: source{r: r, size: size}, scale: 1000000, byNum: map[uint64]*Track{}}

	head, ok, err := f.src.element(0)
	if err != nil {
		return nil, err
	}

	if !ok || head.id != idEBML {
		return nil, errInvalidf("no EBML header")
	}

	body, err := f.src.body(head, maxHeader)
	if err != nil {
		return nil, err
	}

	f.DocType = "matroska"

	for rd := (reader{b: body}); ; {
		id, b, ok := rd.next()
		if !ok {
			break
		}

		if id == idDocType {
			f.DocType = stringOf(b)
		}
	}

	if f.DocType != "matroska" && f.DocType != "webm" {
		return nil, errUnsupportedf("document type %q", f.DocType)
	}

	seg, ok, err := f.src.element(head.end())
	if err != nil {
		return nil, err
	}

	if !ok || seg.id != idSegment {
		return nil, errInvalidf("no segment after the EBML header")
	}

	end := size
	if seg.size != unknownSize {
		end = seg.end()
	}

	if err := f.parseSegment(seg.off, end); err != nil {
		return nil, err
	}

	return f, nil
}

func (f *File) parseSegment(off, end int64) error {
	tracks := false

	for off < end {
		e, ok, err := f.src.element(off)
		if err != nil {
			if tracks {
				return nil
			}

			return err
		}

		if !ok {
			break
		}

		switch e.id {
		case idInfo:
			if err := f.parseInfo(e); err != nil {
				return err
			}
		case idTracks:
			if err := f.parseTracks(e); err != nil {
				return err
			}

			tracks = true
		case idCluster:
			if !tracks {
				return errInvalidf("a cluster before the tracks")
			}

			next, err := f.parseCluster(e, end)
			if err != nil {
				return err
			}

			off = next

			continue
		}

		if e.size == unknownSize {
			return errUnsupportedf("an element 0x%x of unknown size", e.id)
		}

		off = e.end()
	}

	if !tracks {
		return errInvalidf("no tracks")
	}

	return nil
}

func (f *File) parseInfo(e element) error {
	body, err := f.src.body(e, maxHeader)
	if err != nil {
		return err
	}

	var duration float64

	for rd := (reader{b: body}); ; {
		id, b, ok := rd.next()
		if !ok {
			break
		}

		switch id {
		case idTimestampScal:
			f.scale = int64(uintOf(b))
		case idDuration:
			duration = floatOf(b)
		}
	}

	if f.scale <= 0 || f.scale > int64(time.Second) {
		return errInvalidf("timestamp scale %d", f.scale)
	}

	if d := duration * float64(f.scale); d > 0 && d < math.MaxInt64 {
		f.Duration = time.Duration(d)
	}

	return nil
}

func (f *File) parseTracks(e element) error {
	body, err := f.src.body(e, maxHeader)
	if err != nil {
		return err
	}

	for rd := (reader{b: body}); ; {
		id, b, ok := rd.next()
		if !ok {
			break
		}

		if id != idTrackEntry {
			continue
		}

		t, err := f.parseTrack(b)
		if err != nil {
			return err
		}

		if t.Number == 0 || f.byNum[t.Number] != nil {
			return errInvalidf("track number %d", t.Number)
		}

		f.Tracks = append(f.Tracks, t)
		f.byNum[t.Number] = t
	}

	return nil
}

func (f *File) parseTrack(body []byte) (*Track, error) {
	t := &Track{Language: "eng", file: f}

	for rd := (reader{b: body}); ; {
		id, b, ok := rd.next()
		if !ok {
			break
		}

		switch id {
		case idTrackNumber:
			t.Number = uintOf(b)
		case idTrackType:
			t.Type = int(uintOf(b))
		case idCodecID:
			t.Codec = stringOf(b)
		case idCodecPrivate:
			t.CodecPrivate = b
		case idDefaultDur:
			if v := uintOf(b); v < math.MaxInt64 {
				t.DefaultDuration = time.Duration(v)
			}
		case idCodecDelay:
			if v := uintOf(b); v < math.MaxInt64 {
				t.CodecDelay = time.Duration(v)
			}
		case idLanguage:
			t.Language = stringOf(b)
		case idVideo:
			for vr := (reader{b: b}); ; {
				vid, vb, ok := vr.next()
				if !ok {
					break
				}

				v := int(min(uintOf(vb), 1<<20))

				switch vid {
				case idPixelWidth:
					t.Width = v
				case idPixelHeight:
					t.Height = v
				case idDisplayWidth:
					t.DisplayWidth = v
				case idDisplayHeight:
					t.DisplayHeight = v
				}
			}
		case idEncodings:
			if err := t.parseEncodings(b); err != nil {
				return nil, err
			}
		}
	}

	return t, nil
}

func (t *Track) parseEncodings(body []byte) error {
	for rd := (reader{b: body}); ; {
		id, b, ok := rd.next()
		if !ok {
			return nil
		}

		if id != idEncoding {
			continue
		}

		scope, typ := uint64(1), uint64(0)

		var comp []byte

		for er := (reader{b: b}); ; {
			eid, eb, ok := er.next()
			if !ok {
				break
			}

			switch eid {
			case idEncScope:
				scope = uintOf(eb)
			case idEncType:
				typ = uintOf(eb)
			case idCompression:
				comp = eb
			case idEncryption:
				typ = 1
			}
		}

		if scope&1 == 0 {
			continue
		}

		if typ != 0 {
			return errUnsupportedf("encrypted frames in track %d", t.Number)
		}

		algo := uint64(0)

		var settings []byte

		for cr := (reader{b: comp}); ; {
			cid, cb, ok := cr.next()
			if !ok {
				break
			}

			switch cid {
			case idCompAlgo:
				algo = uintOf(cb)
			case idCompSettings:
				settings = cb
			}
		}

		if algo != 3 {
			return errUnsupportedf("compressed frames in track %d", t.Number)
		}

		t.prefix = append(t.prefix, settings...)
	}
}
