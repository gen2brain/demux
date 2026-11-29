package avi

type span struct{ start, end int64 }

const (
	maxHeader  = 1 << 24
	scanResync = 1 << 20
)

func (f *File) read(off int64, n int) ([]byte, error) {
	if off < 0 || n < 0 || off+int64(n) > f.size {
		return nil, ErrInvalid
	}
	b := make([]byte, n)
	if _, err := f.r.ReadAt(b, off); err != nil {
		return nil, err
	}

	return b, nil
}

func pad(n int64) int64 { return n + n&1 }

func (f *File) parse() error {
	h, err := f.read(0, 12)
	if err != nil || fourcc(h) != "RIFF" || fourcc(h[8:]) != "AVI " {
		return ErrInvalid
	}
	end := f.riffEnd(0, le32(h[4:]))
	var movis []span
	var idx1 span
	var moviBase int64 = -1
	hdrl := false
	for p := int64(12); p+8 <= end; {
		c, err := f.read(p, 8)
		if err != nil {
			return err
		}
		id, n := fourcc(c), int64(le32(c[4:]))
		n = min(n, end-p-8)
		switch {
		case id == "LIST" && n >= 4:
			form, err := f.read(p+8, 4)
			if err != nil {
				return err
			}
			switch fourcc(form) {
			case "hdrl":
				if n > maxHeader {
					return ErrInvalid
				}
				b, err := f.read(p+12, int(n-4))
				if err != nil {
					return err
				}
				if err := f.parseHdrl(b); err != nil {
					return err
				}
				hdrl = true
			case "movi":
				if moviBase < 0 {
					moviBase = p + 8
				}
				movis = append(movis, span{p + 12, p + 8 + n})
			}
		case id == "idx1":
			idx1 = span{p + 8, p + 8 + n}
		}
		p += 8 + pad(n)
	}
	if !hdrl || len(f.Streams) == 0 {
		return ErrInvalid
	}
	for p := pad(end); p+12 <= f.size; {
		h, err := f.read(p, 12)
		if err != nil || fourcc(h) != "RIFF" || fourcc(h[8:]) != "AVIX" {
			break
		}
		segEnd := f.riffEnd(p, le32(h[4:]))
		for q := p + 12; q+12 <= segEnd; {
			c, err := f.read(q, 12)
			if err != nil {
				break
			}
			n := min(int64(le32(c[4:])), segEnd-q-8)
			if fourcc(c) == "LIST" && fourcc(c[8:]) == "movi" {
				movis = append(movis, span{q + 12, q + 8 + n})
			}
			q += 8 + pad(n)
		}
		p = pad(segEnd)
	}
	f.index(movis, idx1, moviBase)
	for _, s := range f.Streams {
		s.timing(f)
	}

	return nil
}

func (f *File) riffEnd(p int64, n uint32) int64 {
	if n == 0 || int64(n) > f.size-p-8 {
		return f.size
	}

	return p + 8 + int64(n)
}

func (f *File) parseHdrl(b []byte) error {
	for len(b) >= 8 {
		id, n := fourcc(b), int(min(int64(le32(b[4:])), int64(len(b)-8)))
		d := b[8 : 8+n]
		switch {
		case id == "avih" && n >= 40:
			f.MicroSecPerFrame, f.Flags, f.TotalFrames = le32(d), le32(d[12:]), le32(d[16:])
			f.Width, f.Height = int(le32(d[32:])), int(le32(d[36:]))
		case id == "LIST" && n >= 4 && fourcc(d) == "strl":
			if err := f.parseStrl(d[4:]); err != nil {
				return err
			}
		case id == "LIST" && n >= 4 && fourcc(d) == "odml":
			for o := d[4:]; len(o) >= 12; {
				m := int(min(int64(le32(o[4:])), int64(len(o)-8)))
				if fourcc(o) == "dmlh" && m >= 4 {
					f.TotalFrames = le32(o[8:])
				}
				o = o[8+min(m+m&1, len(o)-8):]
			}
		}
		b = b[8+min(n+n&1, len(b)-8):]
	}

	return nil
}

func (f *File) parseStrl(b []byte) error {
	s := &Stream{file: f}
	var indx []byte
	have := false
	for len(b) >= 8 {
		id, n := fourcc(b), int(min(int64(le32(b[4:])), int64(len(b)-8)))
		d := b[8 : 8+n]
		switch id {
		case "strh":
			if n < 48 {
				return ErrInvalid
			}
			s.Type, s.Handler = fourcc(d), fourcc(d[4:])
			s.Scale, s.Rate, s.Start, s.Length, s.SampleSize = le32(d[20:]), le32(d[24:]), le32(d[28:]), le32(d[32:]), le32(d[44:])
			have = true
		case "strf":
			var err error
			switch s.Type {
			case "vids":
				s.Video, err = ParseBitmapInfo(d)
			case "auds":
				s.Audio, err = ParseWaveFormat(d)
			}
			if err != nil {
				return err
			}
		case "strn":
			for i, c := range d {
				if c == 0 {
					d = d[:i]
					break
				}
			}
			s.Name = string(d)
		case "indx":
			indx = d
		case "vprp":
			if n >= 24 {
				s.AspectX, s.AspectY = int(le32(d[20:])>>16), int(le32(d[20:])&0xffff)
			}
		}
		b = b[8+min(n+n&1, len(b)-8):]
	}
	if !have {
		return ErrInvalid
	}
	f.Streams = append(f.Streams, s)
	f.superIndex = append(f.superIndex, indx)

	return nil
}

func streamNumber(id string) (int, string, bool) {
	if len(id) != 4 || id[0] < '0' || id[0] > '9' || id[1] < '0' || id[1] > '9' {
		return 0, "", false
	}

	return int(id[0]-'0')*10 + int(id[1]-'0'), id[2:], true
}

func (f *File) index(movis []span, idx1 span, moviBase int64) {
	need := make([]bool, len(f.Streams))
	missing := false
	for i, s := range f.Streams {
		if smp, ok := f.readSuperIndex(f.superIndex[i]); ok {
			s.samples = smp
			continue
		}
		need[i], missing = true, true
	}
	if !missing {
		return
	}
	rest := movis
	if idx1.end > idx1.start && len(movis) > 0 && f.readIdx1(idx1, moviBase, need) {
		rest = movis[1:]
	}
	for _, m := range rest {
		f.scan(m, need)
	}
	for i, s := range f.Streams {
		if !need[i] || len(s.samples) == 0 {
			continue
		}
		key := false
		for _, e := range s.samples {
			key = key || e.key
		}
		if !key {
			for k := range s.samples {
				s.samples[k].key = true
			}
		}
	}
}

func (f *File) readSuperIndex(b []byte) ([]sample, bool) {
	if len(b) < 24 || b[3] != 0 || le16(b) != 4 {
		return nil, false
	}
	n := int(le32(b[4:]))
	if n == 0 || n > (len(b)-24)/16 {
		return nil, false
	}
	var out []sample
	budget := 2 * f.size
	for k := range n {
		e := b[24+16*k:]
		off, size := int64(le64(e)), int64(le32(e[8:]))
		if off <= 0 || size < 32 || off+size > f.size || size > budget {
			break
		}
		budget -= size
		c, err := f.read(off, int(size))
		if err != nil || fourcc(c)[:2] != "ix" {
			return nil, false
		}
		smp, ok := f.readStdIndex(c[8:])
		if !ok {
			return nil, false
		}
		out = append(out, smp...)
	}

	return out, len(out) > 0
}

func (f *File) readStdIndex(b []byte) ([]sample, bool) {
	if len(b) < 24 || b[3] != 1 {
		return nil, false
	}
	stride := 4 * int(le16(b))
	if stride < 8 {
		return nil, false
	}
	n := int(le32(b[4:]))
	if n > (len(b)-24)/stride {
		return nil, false
	}
	base := int64(le64(b[12:]))
	out := make([]sample, 0, n)
	for k := range n {
		e := b[24+stride*k:]
		size := le32(e[4:])
		off := base + int64(le32(e))
		s := size &^ (1 << 31)
		if off < 0 || off+int64(s) > f.size {
			break
		}
		out = append(out, sample{offset: off, size: s, key: size>>31 == 0})
	}

	return out, true
}

func (f *File) readIdx1(idx1 span, moviBase int64, need []bool) bool {
	n := (idx1.end - idx1.start) / 16
	if n == 0 || n*16 > maxHeader*16 {
		return false
	}
	b, err := f.read(idx1.start, int(n*16))
	if err != nil {
		return false
	}
	base := int64(-1)
	for k := int64(0); k < n && base < 0; k++ {
		e := b[16*k:]
		id := fourcc(e)
		if _, _, ok := streamNumber(id); !ok || le32(e[4:])&1 != 0 {
			continue
		}
		off := int64(le32(e[8:]))
		for _, cand := range []int64{moviBase, 0} {
			if c, err := f.read(cand+off, 4); err == nil && fourcc(c) == id {
				base = cand
				break
			}
		}
		if base < 0 {
			return false
		}
	}
	if base < 0 {
		return false
	}
	for k := range n {
		e := b[16*k:]
		num, kind, ok := streamNumber(fourcc(e))
		if !ok || num >= len(need) || !need[num] || kind == "pc" || le32(e[4:])&1 != 0 {
			continue
		}
		off, size := base+int64(le32(e[8:]))+8, le32(e[12:])
		if off+int64(size) > f.size {
			break
		}
		s := f.Streams[num]
		s.samples = append(s.samples, sample{offset: off, size: size, key: le32(e[4:])&0x10 != 0})
	}

	return true
}

func (f *File) plausible(p, end int64) (string, int64, bool) {
	if p+8 > end {
		return "", 0, false
	}
	c, err := f.read(p, 8)
	if err != nil {
		return "", 0, false
	}
	id, n := fourcc(c), int64(le32(c[4:]))
	if n > end-p-8 {
		return "", 0, false
	}
	switch {
	case id == "LIST" || id == "JUNK" || id == "idx1" || id[:2] == "ix":
		return id, n, true
	}
	num, kind, ok := streamNumber(id)
	if !ok || num >= len(f.Streams) || kind[0] < 'a' || kind[0] > 'z' || kind[1] < 'a' || kind[1] > 'z' {
		return "", 0, false
	}

	return id, n, true
}

func (f *File) scan(m span, need []bool) {
	for p := m.start; p+8 <= m.end; {
		id, n, ok := f.plausible(p, m.end)
		if !ok {
			q := p + 1
			for ; q < min(m.end, p+scanResync); q++ {
				if _, _, ok := f.plausible(q, m.end); ok {
					break
				}
			}
			if q >= min(m.end, p+scanResync) {
				return
			}
			p = q
			continue
		}
		if id == "LIST" {
			if form, err := f.read(p+8, 4); err == nil && n >= 4 && fourcc(form) == "rec " {
				p += 12
				continue
			}
		}
		if num, kind, ok := streamNumber(id); ok && need[num] && kind != "pc" {
			s := f.Streams[num]
			s.samples = append(s.samples, sample{offset: p + 8, size: uint32(n), key: true})
		}
		next := p + 8 + pad(n)
		if n&1 != 0 {
			if _, _, ok := f.plausible(next, m.end); !ok {
				if _, _, ok := f.plausible(p+8+n, m.end); ok {
					next = p + 8 + n
				}
			}
		}
		p = next
	}
}

func (s *Stream) timing(f *File) {
	if s.Type == "vids" && (s.Rate == 0 || s.Scale == 0) && f.MicroSecPerFrame > 0 {
		s.Scale, s.Rate = f.MicroSecPerFrame, 1000000
	}
	if s.Type == "auds" && (s.Rate == 0 || s.Scale == 0) && s.Audio != nil && s.Audio.AvgBytesPerSec > 0 {
		s.Scale, s.Rate, s.SampleSize = 1, uint32(s.Audio.AvgBytesPerSec), 1
	}
	bytes := int64(0)
	for i := range s.samples {
		e := &s.samples[i]
		if s.Type == "auds" && s.SampleSize > 0 {
			e.ticks = int64(s.Start) + bytes/int64(s.SampleSize)
			bytes += int64(e.size)
			continue
		}
		e.ticks = int64(s.Start) + int64(i)
	}
}
