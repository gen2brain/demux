package mp4

import (
	"math"
	"math/bits"
)

type trex struct {
	entry, dur, size, flags uint32
}

type sampleTable struct {
	stsd, stts, ctts, stsc, stsz, stz2, stco, co64, stss []byte
}

func (f *File) parseMoov(b []byte) (map[uint32]trex, error) {
	defaults := map[uint32]trex{}

	if mvhd := child(b, "mvhd"); mvhd != nil {
		r := &reader{b: mvhd}

		v, _ := r.fullBox()
		if v == 1 {
			r.skip(16)
		} else {
			r.skip(8)
		}

		f.Timescale = r.u32()
		if r.err {
			return nil, errInvalidf("truncated movie header")
		}
	}

	err := eachBox(b, func(typ string, payload []byte) error {
		switch typ {
		case "trak":
			t, err := f.parseTrak(payload)
			if err != nil {
				return err
			}

			if f.byID[t.ID] != nil {
				return errInvalidf("two tracks with ID %d", t.ID)
			}

			f.byID[t.ID] = t
			f.Tracks = append(f.Tracks, t)
		case "mvex":
			return eachBox(payload, func(typ string, payload []byte) error {
				if typ != "trex" {
					return nil
				}

				r := &reader{b: payload}
				r.fullBox()

				id := r.u32()
				d := trex{entry: r.u32(), dur: r.u32(), size: r.u32(), flags: r.u32()}

				if r.err {
					return errInvalidf("truncated track extends box")
				}

				defaults[id] = d

				return nil
			})
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return defaults, nil
}

func (f *File) parseTrak(b []byte) (*Track, error) {
	t := &Track{file: f}

	tkhd := child(b, "tkhd")
	if tkhd == nil {
		return nil, errInvalidf("a track without a header")
	}

	r := &reader{b: tkhd}

	v, _ := r.fullBox()
	if v == 1 {
		r.skip(16)
	} else {
		r.skip(8)
	}

	t.ID = r.u32()
	if r.err {
		return nil, errInvalidf("truncated track header")
	}

	if edts := child(b, "edts"); edts != nil {
		if elst := child(edts, "elst"); elst != nil {
			if err := t.parseElst(elst); err != nil {
				return nil, err
			}
		}
	}

	mdia := child(b, "mdia")
	if mdia == nil {
		return nil, errInvalidf("track %d has no media box", t.ID)
	}

	if err := t.parseMdhd(child(mdia, "mdhd")); err != nil {
		return nil, err
	}

	if hdlr := child(mdia, "hdlr"); hdlr != nil {
		r := &reader{b: hdlr}
		r.fullBox()
		r.skip(4)

		t.Handler = r.str4()
	}

	minf := child(mdia, "minf")
	if minf == nil {
		return nil, errInvalidf("track %d has no media information box", t.ID)
	}

	external, err := parseDref(child(child(minf, "dinf"), "dref"))
	if err != nil {
		return nil, err
	}

	stbl := child(minf, "stbl")
	if stbl == nil {
		return nil, errInvalidf("track %d has no sample table", t.ID)
	}

	var st sampleTable

	err = eachBox(stbl, func(typ string, payload []byte) error {
		switch typ {
		case "stsd":
			st.stsd = payload
		case "stts":
			st.stts = payload
		case "ctts":
			st.ctts = payload
		case "stsc":
			st.stsc = payload
		case "stsz":
			st.stsz = payload
		case "stz2":
			st.stz2 = payload
		case "stco":
			st.stco = payload
		case "co64":
			st.co64 = payload
		case "stss":
			st.stss = payload
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	if err := t.parseStsd(st.stsd, external); err != nil {
		return nil, err
	}

	if len(t.Entries) > 0 {
		t.Codec = t.Entries[0].Codec
		t.Width, t.Height = t.Entries[0].Width, t.Entries[0].Height
	}

	if err := t.parseSamples(&st); err != nil {
		return nil, err
	}

	return t, nil
}

func (t *Track) parseElst(b []byte) error {
	r := &reader{b: b}

	v, _ := r.fullBox()
	n := r.count()

	size := 12
	if v == 1 {
		size = 20
	}

	if r.err || n > r.remaining()/size {
		return errInvalidf("truncated edit list")
	}

	t.Edits = make([]Edit, n)

	for i := range t.Edits {
		e := &t.Edits[i]

		if v == 1 {
			e.Duration = r.u64()
			e.MediaTime = int64(r.u64())
		} else {
			e.Duration = uint64(r.u32())
			e.MediaTime = int64(int32(r.u32()))
		}

		e.Rate = int32(r.u32())
	}

	return nil
}

func (t *Track) parseMdhd(b []byte) error {
	if b == nil {
		return errInvalidf("track %d has no media header", t.ID)
	}

	r := &reader{b: b}

	v, _ := r.fullBox()
	if v == 1 {
		r.skip(16)
		t.Timescale = r.u32()
		r.skip(8)
	} else {
		r.skip(8)
		t.Timescale = r.u32()
		r.skip(4)
	}

	lang := r.u16()

	if r.err || t.Timescale == 0 {
		return errInvalidf("track %d has a bad media header", t.ID)
	}

	if lang != 0 {
		t.Language = string([]byte{
			byte(lang>>10&31) + 0x60, byte(lang>>5&31) + 0x60, byte(lang&31) + 0x60,
		})
	}

	return nil
}

func parseDref(b []byte) ([]bool, error) {
	if b == nil {
		return nil, nil
	}

	r := &reader{b: b}
	r.fullBox()

	n := r.u32()
	if r.err {
		return nil, errInvalidf("truncated data reference box")
	}

	var external []bool

	err := eachBox(b[r.i:], func(typ string, payload []byte) error {
		if uint32(len(external)) == n {
			return nil
		}

		rr := &reader{b: payload}
		_, flags := rr.fullBox()

		external = append(external, rr.err || flags&1 == 0)

		return nil
	})

	return external, err
}

func (t *Track) parseStsd(b []byte, external []bool) error {
	if b == nil {
		return errInvalidf("track %d has no sample descriptions", t.ID)
	}

	r := &reader{b: b}
	r.fullBox()

	n := r.u32()
	if r.err || n == 0 || n > 1<<16 {
		return errInvalidf("track %d has %d sample descriptions", t.ID, n)
	}

	err := eachBox(b[r.i:], func(typ string, payload []byte) error {
		if uint32(len(t.Entries)) == n {
			return nil
		}

		e, err := t.parseEntry(typ, payload, external)
		if err != nil {
			return err
		}

		t.Entries = append(t.Entries, e)

		return nil
	})
	if err != nil {
		return err
	}

	if len(t.Entries) == 0 {
		return errInvalidf("track %d has no sample descriptions", t.ID)
	}

	return nil
}

var configBoxes = []string{"avcC", "hvcC", "av1C", "vpcC", "esds", "dOps", "dfLa", "dac3", "dec3", "alac"}

func (t *Track) parseEntry(typ string, b []byte, external []bool) (SampleEntry, error) {
	e := SampleEntry{Codec: typ}

	r := &reader{b: b}
	r.skip(6)

	ref := int(r.u16())
	if r.err {
		return e, errInvalidf("truncated sample entry")
	}

	if ref >= 1 && ref <= len(external) {
		e.external = external[ref-1]
	}

	var rest []byte

	switch t.Handler {
	case "vide":
		r.skip(16)
		e.Width = int(r.u16())
		e.Height = int(r.u16())
		r.skip(50)

		rest = b[min(r.i, len(b)):]
	case "soun":
		version := r.u16()
		r.skip(6)
		e.Channels = int(r.u16())
		r.skip(6)
		e.SampleRate = int(r.u32() >> 16)

		switch version {
		case 1:
			r.skip(16)
		case 2:
			r.skip(4)

			rate := math.Float64frombits(r.u64())
			e.Channels = int(r.u32())
			r.skip(20)

			e.SampleRate = 0
			if rate >= 1 && rate <= 1<<24 {
				e.SampleRate = int(rate)
			}
		}

		rest = b[min(r.i, len(b)):]
	}

	if r.err {
		return e, errInvalidf("truncated %s sample entry", typ)
	}

	e.encrypted = typ == "encv" || typ == "enca"

	for _, name := range configBoxes {
		if c := child(rest, name); c != nil {
			e.ConfigType, e.Config = name, c

			break
		}
	}

	return e, nil
}

func (t *Track) parseSamples(st *sampleTable) error {
	sizes, uniform, count, err := parseSizes(st)
	if err != nil {
		return err
	}

	if count == 0 {
		return nil
	}

	if sizes == nil && !t.file.fits(count, uniform) {
		return errInvalidf("track %d has %d samples of %d bytes", t.ID, count, uniform)
	}

	if err := t.file.take(t, count); err != nil {
		return err
	}

	offsets, err := parseOffsets(st)
	if err != nil {
		return err
	}

	t.samples = make([]sample, count)

	if err := t.placeSamples(st.stsc, offsets, sizes, uniform); err != nil {
		return err
	}

	if err := t.timeSamples(st.stts, st.ctts); err != nil {
		return err
	}

	return t.syncSamples(st.stss)
}

func parseSizes(st *sampleTable) ([]uint32, uint32, int, error) {
	if st.stsz != nil {
		r := &reader{b: st.stsz}
		r.fullBox()

		uniform := r.u32()
		n := r.count()

		if r.err {
			return nil, 0, 0, errInvalidf("truncated sample size box")
		}

		if uniform != 0 {
			return nil, uniform, n, nil
		}

		if n > r.remaining()/4 {
			return nil, 0, 0, errInvalidf("truncated sample size box")
		}

		sizes := make([]uint32, n)
		for i := range sizes {
			sizes[i] = r.u32()
		}

		return sizes, 0, n, nil
	}

	if st.stz2 != nil {
		r := &reader{b: st.stz2}
		r.fullBox()
		r.skip(3)

		field := int(r.u8())
		n := r.count()

		if r.err || field != 4 && field != 8 && field != 16 || n > r.remaining()*8/field {
			return nil, 0, 0, errInvalidf("bad compact sample size box")
		}

		sizes := make([]uint32, n)

		for i := range sizes {
			switch field {
			case 4:
				v := r.b[r.i+i/2]
				if i%2 == 0 {
					sizes[i] = uint32(v >> 4)
				} else {
					sizes[i] = uint32(v & 15)
				}
			case 8:
				sizes[i] = uint32(r.u8())
			case 16:
				sizes[i] = uint32(r.u16())
			}
		}

		return sizes, 0, n, nil
	}

	return nil, 0, 0, errInvalidf("no sample size box")
}

func parseOffsets(st *sampleTable) ([]uint64, error) {
	b, size := st.stco, 4
	if b == nil {
		b, size = st.co64, 8
	}

	if b == nil {
		return nil, errInvalidf("no chunk offset box")
	}

	r := &reader{b: b}
	r.fullBox()

	n := r.count()
	if r.err || n > r.remaining()/size {
		return nil, errInvalidf("truncated chunk offset box")
	}

	offsets := make([]uint64, n)
	for i := range offsets {
		offsets[i] = r.uint(size)
	}

	return offsets, nil
}

func (t *Track) placeSamples(stsc []byte, offsets []uint64, sizes []uint32, uniform uint32) error {
	if stsc == nil {
		return errInvalidf("no sample to chunk box")
	}

	r := &reader{b: stsc}
	r.fullBox()

	n := r.count()
	if r.err || n > r.remaining()/12 {
		return errInvalidf("truncated sample to chunk box")
	}

	type run struct{ first, per, entry uint32 }

	runs := make([]run, n)

	for i := range runs {
		runs[i] = run{r.u32(), r.u32(), r.u32()}

		if runs[i].first == 0 || i > 0 && runs[i].first <= runs[i-1].first ||
			runs[i].entry == 0 || int(runs[i].entry) > len(t.Entries) {
			return errInvalidf("bad sample to chunk entry %d", i)
		}
	}

	k := 0

	for i, ru := range runs {
		last := uint32(len(offsets))
		if i+1 < len(runs) {
			last = min(last, runs[i+1].first-1)
		}

		for c := ru.first; c <= last && k < len(t.samples); c++ {
			off := offsets[c-1]

			for range ru.per {
				if k == len(t.samples) {
					break
				}

				size := uniform
				if sizes != nil {
					size = sizes[k]
				}

				t.samples[k] = sample{off: off, size: size, entry: uint16(ru.entry - 1)}
				off += uint64(size)
				k++
			}
		}
	}

	if k < len(t.samples) {
		return errInvalidf("track %d places %d of %d samples in chunks", t.ID, k, len(t.samples))
	}

	return nil
}

func (t *Track) timeSamples(stts, ctts []byte) error {
	if stts == nil {
		return errInvalidf("no decoding time box")
	}

	r := &reader{b: stts}
	r.fullBox()

	n := r.count()
	if r.err || n > r.remaining()/8 {
		return errInvalidf("truncated decoding time box")
	}

	var dts int64

	k := 0

	for range n {
		count, delta := r.u32(), r.u32()

		for ; count > 0 && k < len(t.samples); count-- {
			t.samples[k].dts = dts
			t.samples[k].dur = delta
			dts += int64(delta)
			k++
		}
	}

	if k < len(t.samples) {
		return errInvalidf("track %d times %d of %d samples", t.ID, k, len(t.samples))
	}

	if ctts == nil {
		return nil
	}

	r = &reader{b: ctts}
	r.fullBox()

	n = r.count()
	if r.err || n > r.remaining()/8 {
		return errInvalidf("truncated composition offset box")
	}

	k = 0

	for range n {
		count, off := r.u32(), int32(r.u32())

		for ; count > 0 && k < len(t.samples); count-- {
			t.samples[k].cto = off
			k++
		}
	}

	if k < len(t.samples) {
		return errInvalidf("track %d offsets %d of %d samples", t.ID, k, len(t.samples))
	}

	return nil
}

func (t *Track) syncSamples(stss []byte) error {
	if stss == nil {
		for i := range t.samples {
			t.samples[i].key = true
		}

		return nil
	}

	r := &reader{b: stss}
	r.fullBox()

	n := r.count()
	if r.err || n > r.remaining()/4 {
		return errInvalidf("truncated sync sample box")
	}

	for range n {
		i := r.count()
		if i < 1 || i > len(t.samples) {
			return errInvalidf("sync sample %d of %d", i, len(t.samples))
		}

		t.samples[i-1].key = true
	}

	return nil
}

func (t *Track) finish() error {
	var delay uint64

	for _, e := range t.Edits {
		if e.MediaTime == -1 {
			if delay+e.Duration < delay {
				return errInvalidf("track %d has an edit list longer than 2^64", t.ID)
			}

			delay += e.Duration

			continue
		}

		scale := uint64(t.file.Timescale)
		if scale == 0 {
			scale = uint64(t.Timescale)
		}

		hi, lo := bits.Mul64(delay, uint64(t.Timescale))
		if hi >= scale {
			return errInvalidf("track %d starts %d ticks late", t.ID, delay)
		}

		ticks, _ := bits.Div64(hi, lo, scale)
		if ticks > math.MaxInt64/2 || e.MediaTime > math.MaxInt64/2 || e.MediaTime < 0 {
			return errInvalidf("track %d has an edit at %d", t.ID, e.MediaTime)
		}

		t.shift = int64(ticks) - e.MediaTime

		break
	}

	return nil
}
