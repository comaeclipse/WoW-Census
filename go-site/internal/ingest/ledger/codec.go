// Package ledger decodes source accounting events without executing add-on code.
package ledger

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789()"

type reader struct {
	b           []byte
	p, n, depth int
	strs        []string
	tabs        []map[string]any
}

func (r *reader) take(n int) ([]byte, error) {
	if n < 0 || n > len(r.b)-r.p {
		return nil, fmt.Errorf("truncated LibSerialize value")
	}
	b := r.b[r.p : r.p+n]
	r.p += n
	return b, nil
}
func (r *reader) integer(n int) (int64, error) {
	b, e := r.take(n)
	if e != nil {
		return 0, e
	}
	var v int64
	for _, b := range b {
		v = v<<8 | int64(b)
	}
	return v, nil
}
func (r *reader) str(n int) (any, error) {
	b, e := r.take(n)
	if e != nil {
		return nil, e
	}
	s := string(b)
	if n > 2 {
		r.strs = append(r.strs, s)
	}
	return s, nil
}
func (r *reader) table(a, m int) (any, error) {
	if a < 0 || m < 0 || a+m > 1000000 {
		return nil, fmt.Errorf("LibSerialize table budget")
	}
	out := map[string]any{}
	r.tabs = append(r.tabs, out)
	for i := 1; i <= a; i++ {
		v, e := r.obj()
		if e != nil {
			return nil, e
		}
		out[strconv.Itoa(i)] = v
	}
	for i := 0; i < m; i++ {
		k, e := r.obj()
		if e != nil {
			return nil, e
		}
		v, e := r.obj()
		if e != nil {
			return nil, e
		}
		switch k := k.(type) {
		case string:
			out[k] = v
		case int64:
			out[strconv.FormatInt(k, 10)] = v
		default:
			return nil, fmt.Errorf("unsupported LibSerialize map key")
		}
	}
	return listify(out, 0)
}
func (r *reader) obj() (any, error) {
	r.n++
	r.depth++
	defer func() { r.depth-- }()
	if r.n > 2000000 || r.depth > 64 {
		return nil, fmt.Errorf("LibSerialize object budget")
	}
	v, e := r.integer(1)
	if e != nil {
		return nil, e
	}
	if v%2 == 1 {
		return (v - 1) / 2, nil
	}
	if v%4 == 2 {
		typ := (v - 2) / 4
		count := int(typ / 4)
		switch typ % 4 {
		case 0:
			return r.str(count)
		case 1:
			return r.table(0, count)
		case 2:
			return r.table(count, 0)
		case 3:
			return r.table(count%4+1, count/4+1)
		}
	}
	if v%8 == 4 {
		hi, e := r.integer(1)
		if e != nil {
			return nil, e
		}
		packed := hi*256 + v
		if v%16 == 12 {
			return -(packed - 12) / 16, nil
		}
		return (packed - 4) / 16, nil
	}
	typ := v / 8
	switch {
	case typ == 0:
		return nil, nil
	case typ >= 1 && typ <= 8:
		n := []int{0, 2, 2, 3, 3, 4, 4, 7, 7}[typ]
		x, e := r.integer(n)
		if typ%2 == 0 {
			x = -x
		}
		return x, e
	case typ == 9:
		b, e := r.take(8)
		if e != nil {
			return nil, e
		}
		f := math.Float64frombits(binary.BigEndian.Uint64(b))
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("nonfinite LibSerialize value")
		}
		return f, nil
	case typ == 10 || typ == 11:
		n, e := r.integer(1)
		if e != nil {
			return nil, e
		}
		b, e := r.take(int(n))
		if e != nil {
			return nil, e
		}
		f, e := strconv.ParseFloat(string(b), 64)
		if typ == 11 {
			f = -f
		}
		return f, e
	case typ == 12:
		return true, nil
	case typ == 13:
		return false, nil
	case typ >= 14 && typ <= 16:
		n, e := r.integer(int(typ - 13))
		if e != nil {
			return nil, e
		}
		return r.str(int(n))
	case typ >= 17 && typ <= 19:
		n, e := r.integer(int(typ - 16))
		if e != nil {
			return nil, e
		}
		return r.table(0, int(n))
	case typ >= 20 && typ <= 22:
		n, e := r.integer(int(typ - 19))
		if e != nil {
			return nil, e
		}
		return r.table(int(n), 0)
	case typ >= 23 && typ <= 25:
		a, e := r.integer(int(typ - 22))
		if e != nil {
			return nil, e
		}
		m, e := r.integer(int(typ - 22))
		if e != nil {
			return nil, e
		}
		return r.table(int(a), int(m))
	case typ >= 26 && typ <= 28:
		i, e := r.integer(int(typ - 25))
		if e != nil || i < 1 || i > int64(len(r.strs)) {
			return nil, fmt.Errorf("invalid LibSerialize string reference")
		}
		return r.strs[i-1], nil
	case typ >= 29 && typ <= 31:
		i, e := r.integer(int(typ - 28))
		if e != nil || i < 1 || i > int64(len(r.tabs)) {
			return nil, fmt.Errorf("invalid LibSerialize table reference")
		}
		return r.tabs[i-1], nil
	}
	return nil, fmt.Errorf("unsupported LibSerialize type")
}
func decodeBlob(text string) (any, error) {
	text = strings.TrimSpace(text)
	if len(text) > 64<<20 {
		return nil, fmt.Errorf("journalator input budget")
	}
	var cache uint32
	bits := uint(0)
	buf := make([]byte, 0, len(text)*3/4)
	for _, c := range text {
		i := strings.IndexRune(alphabet, c)
		if i < 0 {
			return nil, fmt.Errorf("invalid LibDeflate print encoding")
		}
		cache |= uint32(i) << bits
		bits += 6
		for bits >= 8 {
			buf = append(buf, byte(cache))
			cache >>= 8
			bits -= 8
		}
	}
	z := flate.NewReader(bytes.NewReader(buf))
	defer z.Close()
	b, e := io.ReadAll(io.LimitReader(z, (64<<20)+1))
	if e != nil {
		return nil, e
	}
	if len(b) > 64<<20 {
		return nil, fmt.Errorf("journalator inflated budget")
	}
	r := reader{b: b}
	version, e := r.integer(1)
	if e != nil || version > 1 {
		return nil, fmt.Errorf("unsupported LibSerialize version")
	}
	var out []any
	for r.p < len(b) {
		v, e := r.obj()
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	if len(out) == 1 {
		return listify(out[0], 0)
	}
	return listify(out, 0)
}

func listify(v any, depth int) (any, error) {
	if depth > 64 {
		return nil, fmt.Errorf("cyclic or over-deep LibSerialize table")
	}
	if m, ok := v.(map[string]any); ok {
		out := map[string]any{}
		for k, v := range m {
			x, e := listify(v, depth+1)
			if e != nil {
				return nil, e
			}
			out[k] = x
		}
		if len(m) > 0 {
			a := make([]any, len(m))
			valid := true
			for k, v := range out {
				i, e := strconv.Atoi(k)
				if e != nil || i < 1 || i > len(m) {
					valid = false
					break
				}
				a[i-1] = v
			}
			if valid {
				return a, nil
			}
		}
		return out, nil
	}
	if a, ok := v.([]any); ok {
		out := make([]any, len(a))
		for i, v := range a {
			x, e := listify(v, depth+1)
			if e != nil {
				return nil, e
			}
			out[i] = x
		}
		return out, nil
	}
	return v, nil
}
