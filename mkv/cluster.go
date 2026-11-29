package mkv

import (
	"errors"
	"fmt"
	"math"
)

func (f *File) parseCluster(c element, segEnd int64) (int64, error) {
	end := segEnd
	if c.size != unknownSize {
		end = c.end()
	}

	var ts int64

	for off := c.off; off < end; {
		e, ok, err := f.src.element(off)
		if err != nil {
			return 0, err
		}

		if !ok {
			return end, nil
		}

		if c.size == unknownSize && topLevel(e.id) {
			return off, nil
		}

		if e.size == unknownSize {
			return 0, errInvalidf("an element 0x%x of unknown size in a cluster", e.id)
		}

		switch e.id {
		case idTimestamp:
			b, err := f.src.body(e, 8)
			if err != nil {
				return 0, err
			}

			ts = int64(min(uintOf(b), math.MaxInt64>>1))
		case idSimpleBlock:
			if err := f.block(e, ts, true, false); err != nil {
				return 0, err
			}
		case idBlockGroup:
			if err := f.group(e, ts); err != nil {
				return 0, err
			}
		}

		off = e.end()
	}

	return end, nil
}

func (f *File) group(g element, ts int64) error {
	var (
		block     element
		haveBlock bool
		ref       bool
	)

	for off := g.off; off < g.end(); {
		e, ok, err := f.src.element(off)
		if err != nil {
			return err
		}

		if !ok || e.size == unknownSize {
			break
		}

		switch e.id {
		case idBlock:
			block, haveBlock = e, true
		case idReference:
			ref = true
		}

		off = e.end()
	}

	if !haveBlock {
		return nil
	}

	return f.block(block, ts, false, !ref)
}

func (f *File) block(e element, ts int64, simple, groupKey bool) error {
	head, err := f.src.peek(e.off, int(min(e.size, 4096)))
	if err != nil {
		return err
	}

	num, n, ok := readSize(head)
	if !ok || num == unknownSize || len(head) < n+3 {
		return errInvalidf("a bad block header at %d", e.off)
	}

	t := f.byNum[uint64(num)]
	if t == nil {
		return nil
	}

	rel := int64(int16(uint16(head[n])<<8 | uint16(head[n+1])))
	flags := head[n+2]
	pos := n + 3

	key := groupKey
	if simple {
		key = flags&0x80 != 0
	}

	if ts+rel > math.MaxInt64/f.scale || ts+rel < math.MinInt64/f.scale {
		return errInvalidf("block at %d: timestamp %d past the range of a duration", e.off, ts+rel)
	}

	delay := (int64(t.CodecDelay) + f.scale/2) / f.scale
	pts := (ts + rel - delay) * f.scale

	sizes, pos, err := lace(head, pos, e.size, flags>>1&3)
	if err != nil {
		return errInvalidf("block at %d: %v", e.off, err)
	}

	if f.count+len(sizes) > maxFrames {
		return errUnsupportedf("more than %d frames", maxFrames)
	}

	f.count += len(sizes)

	at := e.off + int64(pos)

	for k, size := range sizes {
		if size > math.MaxUint32-int64(len(t.prefix)) {
			return errUnsupportedf("a frame of %d bytes", size)
		}

		t.frames = append(t.frames, frame{
			off:  at,
			size: uint32(size),
			key:  key,
			pts:  pts + int64(k)*int64(t.DefaultDuration),
		})

		at += size
	}

	return nil
}

func lace(head []byte, pos int, total int64, kind byte) ([]int64, int, error) {
	if kind == 0 {
		if int64(pos) > total {
			return nil, 0, errors.New("a block shorter than its header")
		}

		return []int64{total - int64(pos)}, pos, nil
	}

	if pos >= len(head) {
		return nil, 0, errors.New("no lace count")
	}

	count := int(head[pos]) + 1
	pos++

	sizes := make([]int64, count)

	var sum int64

	switch kind {
	case 1:
		for i := range count - 1 {
			for {
				if pos >= len(head) {
					return nil, 0, errors.New("a truncated Xiph lace")
				}

				b := head[pos]
				pos++
				sizes[i] += int64(b)

				if b != 255 {
					break
				}
			}

			sum += sizes[i]
		}
	case 3:
		for i := range count - 1 {
			v, n, ok := readSize(head[min(pos, len(head)):])
			if !ok || v == unknownSize {
				return nil, 0, errors.New("a bad EBML lace")
			}

			pos += n

			if i == 0 {
				sizes[i] = v
			} else {
				sizes[i] = sizes[i-1] + v - (int64(1)<<(7*n-1) - 1)
			}

			if sizes[i] < 0 {
				return nil, 0, errors.New("a negative EBML lace size")
			}

			sum += sizes[i]
		}
	case 2:
		rest := total - int64(pos)
		if rest < 0 || rest%int64(count) != 0 {
			return nil, 0, fmt.Errorf("a fixed lace of %d bytes in %d frames", rest, count)
		}

		for i := range sizes {
			sizes[i] = rest / int64(count)
		}

		return sizes, pos, nil
	}

	last := total - int64(pos) - sum
	if last < 0 || sum < 0 {
		return nil, 0, errors.New("lace sizes past the end of the block")
	}

	sizes[count-1] = last

	return sizes, pos, nil
}
