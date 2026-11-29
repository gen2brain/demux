package mp4

const (
	tfhdBaseOffset = 0x1
	tfhdEntry      = 0x2
	tfhdDuration   = 0x8
	tfhdSize       = 0x10
	tfhdFlags      = 0x20
	tfhdBaseIsMoof = 0x20000
	trunDataOffset = 0x1
	trunFirstFlags = 0x4
	trunDuration   = 0x100
	trunSize       = 0x200
	trunFlags      = 0x400
	trunCompOffset = 0x800
	sampleNonSync  = 0x10000
)

func (f *File) parseMoof(m extent, defaults map[uint32]trex) error {
	if m.n > maxMoof {
		return errUnsupportedf("a movie fragment box of %d bytes", m.n)
	}

	b, err := f.src.at(m.off, m.n)
	if err != nil {
		return err
	}

	start, next := m.start, m.start

	return eachBox(b, func(typ string, payload []byte) error {
		if typ != "traf" {
			return nil
		}

		end, err := f.parseTraf(payload, start, next, defaults)
		if err != nil {
			return err
		}

		next = end

		return nil
	})
}

func (f *File) parseTraf(b []byte, moof, prev uint64, defaults map[uint32]trex) (uint64, error) {
	tfhd := child(b, "tfhd")
	if tfhd == nil {
		return 0, errInvalidf("a track fragment without a header")
	}

	r := &reader{b: tfhd}
	_, flags := r.fullBox()

	t := f.Track(r.u32())
	if t == nil {
		return 0, errInvalidf("a fragment of an unknown track")
	}

	d := defaults[t.ID]

	base := prev
	if flags&tfhdBaseIsMoof != 0 {
		base = moof
	}

	if flags&tfhdBaseOffset != 0 {
		base = r.u64()
	}

	if flags&tfhdEntry != 0 {
		d.entry = r.u32()
	}

	if flags&tfhdDuration != 0 {
		d.dur = r.u32()
	}

	if flags&tfhdSize != 0 {
		d.size = r.u32()
	}

	if flags&tfhdFlags != 0 {
		d.flags = r.u32()
	}

	if r.err {
		return 0, errInvalidf("truncated track fragment header")
	}

	if d.entry == 0 || int(d.entry) > len(t.Entries) {
		return 0, errInvalidf("track %d fragment names sample description %d", t.ID, d.entry)
	}

	dts := t.endDTS()

	if tfdt := child(b, "tfdt"); tfdt != nil {
		r := &reader{b: tfdt}

		v, _ := r.fullBox()
		if v == 1 {
			dts = int64(r.u64())
		} else {
			dts = int64(r.u32())
		}

		if r.err || dts < 0 {
			return 0, errInvalidf("bad track fragment decode time")
		}
	}

	pos := base

	err := eachBox(b, func(typ string, payload []byte) error {
		if typ != "trun" {
			return nil
		}

		var err error

		pos, dts, err = t.parseTrun(payload, base, pos, dts, &d)

		return err
	})

	return pos, err
}

func (t *Track) parseTrun(b []byte, base, pos uint64, dts int64, d *trex) (uint64, int64, error) {
	r := &reader{b: b}
	_, flags := r.fullBox()

	n := r.count()

	if flags&trunDataOffset != 0 {
		off := int64(int32(r.u32()))
		if off < 0 && uint64(-off) > base {
			return 0, 0, errInvalidf("a track run before the start of the file")
		}

		pos = uint64(int64(base) + off)
	}

	first, hasFirst := uint32(0), flags&trunFirstFlags != 0
	if hasFirst {
		first = r.u32()
	}

	per := 0
	for _, bit := range []uint32{trunDuration, trunSize, trunFlags, trunCompOffset} {
		if flags&bit != 0 {
			per += 4
		}
	}

	if r.err || per > 0 && n > r.remaining()/per {
		return 0, 0, errInvalidf("truncated track run")
	}

	if flags&trunSize == 0 && !t.file.fits(n, d.size) {
		return 0, 0, errInvalidf("track %d runs %d samples of %d bytes past the end of the file", t.ID, n, d.size)
	}

	if err := t.file.take(t, n); err != nil {
		return 0, 0, err
	}

	for i := range n {
		s := sample{off: pos, dur: d.dur, size: d.size, dts: dts, entry: uint16(d.entry - 1)}

		sf := d.flags
		if i == 0 && hasFirst {
			sf = first
		}

		if flags&trunDuration != 0 {
			s.dur = r.u32()
		}

		if flags&trunSize != 0 {
			s.size = r.u32()
		}

		if flags&trunFlags != 0 {
			sf = r.u32()
		}

		if flags&trunCompOffset != 0 {
			s.cto = int32(r.u32())
		}

		s.key = sf&sampleNonSync == 0

		t.samples = append(t.samples, s)

		pos += uint64(s.size)
		dts += int64(s.dur)
	}

	return pos, dts, nil
}

func (t *Track) endDTS() int64 {
	if len(t.samples) == 0 {
		return 0
	}

	s := &t.samples[len(t.samples)-1]

	return s.dts + int64(s.dur)
}
