package rolling

import (
	"encoding/binary"
	"fmt"
	"sort"
)

const maxScopesPerIdentity = 4096
const maxPayloadBytes = 262144

// Versioned, lossless state records group identical contributions across scopes.
// The root row has the only due index; no secondary identity index is needed.
// A corrupt/unsupported payload fails the transaction, never resets counters.
func encodeStates(in map[int32]*State) ([]byte, *int, error) {
	if len(in) == 0 || len(in) > maxScopesPerIdentity {
		return nil, nil, fmt.Errorf("rolling: invalid scope count %d", len(in))
	}
	scopes := make([]int32, 0, len(in))
	for scope := range in {
		scopes = append(scopes, scope)
	}
	sort.Slice(scopes, func(i, j int) bool { return scopes[i] < scopes[j] })
	type group struct {
		data   []byte
		scopes []int32
	}
	groups := []group{}
	byState := map[string]int{}
	var next *int
	for _, scope := range scopes {
		s := in[scope]
		if scope <= 0 || s == nil || s.First <= 0 || s.First > 2147483647 || s.Last < 0 || s.Last > 2147483647 || s.Days >= 1<<60 || s.Flags < 0 || s.Flags > 127 {
			return nil, nil, fmt.Errorf("rolling: invalid state for scope %d", scope)
		}
		values := []uint64{uint64(s.First), uint64(s.Last), s.Days, uint64(s.Flags)}
		for _, p := range []*int{s.Min7, s.Min30, s.Next} {
			if p == nil {
				values = append(values, 0)
			} else if *p > 0 && *p <= 2147483647 {
				values = append(values, uint64(*p))
			} else {
				return nil, nil, fmt.Errorf("rolling: invalid state day")
			}
		}
		data := []byte{}
		for _, v := range values {
			data = binary.AppendUvarint(data, v)
		}
		index, ok := byState[string(data)]
		if !ok {
			index = len(groups)
			byState[string(data)] = index
			groups = append(groups, group{data: data})
		}
		groups[index].scopes = append(groups[index].scopes, scope)
		if s.Next != nil && (next == nil || *s.Next < *next) {
			next = pointer(*s.Next)
		}
	}
	out := binary.AppendUvarint([]byte{1}, uint64(len(groups)))
	for _, g := range groups {
		out = append(out, g.data...)
		out = binary.AppendUvarint(out, uint64(len(g.scopes)))
		var previous int32
		for _, scope := range g.scopes {
			out = binary.AppendUvarint(out, uint64(scope-previous))
			previous = scope
		}
	}
	if len(out) > maxPayloadBytes {
		return nil, nil, fmt.Errorf("rolling: payload budget exceeded")
	}
	return out, next, nil
}

func decodeStates(data []byte) (map[int32]*State, error) {
	if len(data) < 2 || len(data) > maxPayloadBytes || data[0] != 1 {
		return nil, fmt.Errorf("rolling: unsupported or invalid state payload")
	}
	data = data[1:]
	read := func() (uint64, error) {
		v, n := binary.Uvarint(data)
		if n <= 0 {
			return 0, fmt.Errorf("rolling: truncated or overflowing payload")
		}
		data = data[n:]
		return v, nil
	}
	groups, err := read()
	if err != nil || groups == 0 || groups > maxScopesPerIdentity {
		return nil, fmt.Errorf("rolling: invalid payload group count")
	}
	out := map[int32]*State{}
	for g := uint64(0); g < groups; g++ {
		var v [7]uint64
		for i := range v {
			v[i], err = read()
			if err != nil {
				return nil, err
			}
		}
		if v[0] == 0 || v[0] > 2147483647 || v[1] > 2147483647 || v[2] >= 1<<60 || v[3] > 127 || v[4] > 2147483647 || v[5] > 2147483647 || v[6] > 2147483647 {
			return nil, fmt.Errorf("rolling: invalid payload state")
		}
		s := State{First: int(v[0]), Last: int(v[1]), Days: v[2], Flags: int16(v[3])}
		for i, p := range []**int{&s.Min7, &s.Min30, &s.Next} {
			if v[i+4] > 0 {
				*p = pointer(int(v[i+4]))
			}
		}
		n, err := read()
		if err != nil || n == 0 || n > maxScopesPerIdentity || uint64(len(out))+n > maxScopesPerIdentity {
			return nil, fmt.Errorf("rolling: payload scope budget exceeded")
		}
		var previous uint64
		for i := uint64(0); i < n; i++ {
			delta, err := read()
			if err != nil || delta == 0 || delta > 2147483647-previous {
				return nil, fmt.Errorf("rolling: invalid payload scope")
			}
			previous += delta
			scope := int32(previous)
			if _, exists := out[scope]; exists {
				return nil, fmt.Errorf("rolling: duplicate payload scope")
			}
			copy := s
			out[scope] = &copy
		}
	}
	if len(data) != 0 {
		return nil, fmt.Errorf("rolling: trailing payload data")
	}
	return out, nil
}
