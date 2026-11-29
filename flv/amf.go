package flv

import (
	"encoding/binary"
	"math"
	"time"
)

const amfDepth = 32

type amf struct {
	b   []byte
	pos int
	bad bool
}

func (a *amf) take(n int) []byte {
	if a.bad || n < 0 || len(a.b)-a.pos < n {
		a.bad = true

		return nil
	}

	b := a.b[a.pos : a.pos+n]
	a.pos += n

	return b
}

func (a *amf) u16() int {
	b := a.take(2)
	if b == nil {
		return 0
	}

	return int(binary.BigEndian.Uint16(b))
}

func (a *amf) u32() int {
	b := a.take(4)
	if b == nil {
		return 0
	}

	return int(binary.BigEndian.Uint32(b))
}

func (a *amf) number() float64 {
	b := a.take(8)
	if b == nil {
		return 0
	}

	return math.Float64frombits(binary.BigEndian.Uint64(b))
}

func (a *amf) str(n int) string {
	return string(a.take(n))
}

func (a *amf) value(depth int) any {
	t := a.take(1)
	if t == nil {
		return nil
	}

	switch t[0] {
	case 0:
		return a.number()
	case 1:
		b := a.take(1)

		return b != nil && b[0] != 0
	case 2:
		return a.str(a.u16())
	case 3:
		return a.object(depth)
	case 5, 6:
		return nil
	case 7:
		a.u16()

		return nil
	case 8:
		a.u32()

		return a.object(depth)
	case 10:
		return a.array(depth)
	case 11:
		ms := a.number()
		a.take(2)

		if math.IsNaN(ms) || math.Abs(ms) > 9e15 {
			return time.Time{}
		}

		return time.UnixMilli(int64(ms)).UTC()
	case 12, 15:
		return a.str(a.u32())
	case 16:
		a.str(a.u16())

		return a.object(depth)
	}

	a.bad = true

	return nil
}

func (a *amf) object(depth int) map[string]any {
	if depth >= amfDepth {
		a.bad = true

		return nil
	}

	m := map[string]any{}

	for !a.bad {
		if a.pos == len(a.b) {
			return m
		}

		key := a.str(a.u16())

		if key == "" && a.pos < len(a.b) && a.b[a.pos] == 9 {
			a.pos++

			return m
		}

		m[key] = a.value(depth + 1)
	}

	return m
}

func (a *amf) array(depth int) []any {
	if depth >= amfDepth {
		a.bad = true

		return nil
	}

	n := a.u32()

	var out []any

	for i := 0; i < n && !a.bad; i++ {
		out = append(out, a.value(depth+1))
	}

	return out
}

func parseScript(b []byte) (string, map[string]any, bool) {
	a := &amf{b: b}

	name, ok := a.value(0).(string)
	if !ok || a.bad {
		return "", nil, false
	}

	m, ok := a.value(0).(map[string]any)
	if !ok || a.bad {
		return "", nil, false
	}

	return name, m, true
}
