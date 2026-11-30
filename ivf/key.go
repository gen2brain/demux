package ivf

func key(fourcc string, b []byte, reduced *bool) bool {
	switch fourcc {
	case "VP80":
		return len(b) > 0 && b[0]&1 == 0
	case "VP90":
		return vp9Key(b)
	case "AV01":
		return av1Key(b, reduced)
	}

	return false
}

func vp9Key(b []byte) bool {
	if len(b) == 0 || b[0]>>6 != 2 {
		return false
	}

	bit := 4
	if b[0]>>4&3 == 3 {
		bit++
	}

	if b[0]>>(7-bit)&1 != 0 {
		return false
	}

	bit++

	return b[0]>>(7-bit)&1 == 0
}

func av1Key(data []byte, reduced *bool) bool {
	seq := false

	for len(data) > 0 {
		typ, ext, sized := data[0]>>3&15, data[0]&4 != 0, data[0]&2 != 0

		hdr := 1
		if ext {
			hdr++
		}

		if !sized || hdr >= len(data) {
			return false
		}

		var size uint64

		n := 0
		for ; n < 8 && hdr+n < len(data); n++ {
			b := data[hdr+n]
			size |= uint64(b&127) << (7 * n)

			if b < 128 {
				break
			}
		}

		start := hdr + n + 1
		if start > len(data) {
			return false
		}

		payload := data[start:]
		data = nil

		if size < uint64(len(payload)) {
			payload, data = payload[:size], payload[size:]
		}

		switch typ {
		case 1:
			if len(payload) > 0 {
				*reduced, seq = payload[0]&8 != 0, true
			}
		case 3, 6:
			if len(payload) == 0 {
				return false
			}

			return seq && (*reduced || payload[0]&0xe0 == 0)
		}
	}

	return false
}
