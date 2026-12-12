package rolling

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestCompactStateRoundTripAndCanonicalEncoding(t *testing.T) {
	r := rand.New(rand.NewSource(709))
	for trial := 0; trial < 1000; trial++ {
		states := map[int32]*State{}
		for i := 0; i < 1+r.Intn(20); i++ {
			days := []int{}
			for j := 0; j < 15; j++ {
				days = append(days, 20800-r.Intn(100))
			}
			s := Build(Evidence{First: 19000 + r.Intn(500), Days: days}, 20800)
			scope := int32(1 + r.Intn(10000))
			states[scope] = s
			if r.Intn(2) == 0 {
				states[scope+10000] = s
			}
		}
		encoded, next, err := encodeStates(states)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := decodeStates(encoded)
		if err != nil {
			t.Fatal(err)
		}
		if len(states) != len(decoded) {
			t.Fatal("scope loss")
		}
		for k, s := range states {
			if !same(s, decoded[k]) {
				t.Fatalf("state loss scope=%d", k)
			}
		}
		again, nextAgain, err := encodeStates(decoded)
		if err != nil || !bytes.Equal(encoded, again) || (next == nil) != (nextAgain == nil) || next != nil && *next != *nextAgain {
			t.Fatal("noncanonical encoding", err)
		}
	}
	common := Build(Evidence{First: 19000, Days: []int{20799, 20790}}, 20800)
	payload, _, err := encodeStates(map[int32]*State{1: common, 2: common, 3: common, 4: common})
	if err != nil || len(payload) > 48 {
		t.Fatalf("shared-state footprint=%d error=%v", len(payload), err)
	}
}

func TestCompactStateRejectsCorruptionAndBounds(t *testing.T) {
	s := Build(Evidence{First: 19000, Days: []int{20800}}, 20800)
	data, _, err := encodeStates(map[int32]*State{1: s, 7: s})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(data); i++ {
		if _, err := decodeStates(data[:i]); err == nil {
			t.Fatalf("truncation accepted at %d", i)
		}
	}
	if _, err := decodeStates(append(append([]byte(nil), data...), 0)); err == nil {
		t.Fatal("trailing data accepted")
	}
	for _, bad := range [][]byte{{2, 0}, {1, 0}, {1, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255}} {
		if _, err := decodeStates(bad); err == nil {
			t.Fatal("bad header accepted")
		}
	}
	states := map[int32]*State{}
	for i := 1; i <= maxScopesPerIdentity+1; i++ {
		states[int32(i)] = s
	}
	if _, _, err := encodeStates(states); err == nil {
		t.Fatal("unbounded scope set accepted")
	}
}

func FuzzCompactStateDecode(f *testing.F) {
	s := Build(Evidence{First: 19000, Days: []int{20800, 20790}}, 20800)
	seed, _, _ := encodeStates(map[int32]*State{1: s, 2: s})
	f.Add(seed)
	f.Add([]byte{1, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		states, err := decodeStates(data)
		if err != nil {
			return
		}
		encoded, _, err := encodeStates(states)
		if err != nil {
			t.Fatal("decoded state cannot encode", err)
		}
		again, err := decodeStates(encoded)
		if err != nil || len(again) != len(states) {
			t.Fatal("round-trip failed", err)
		}
	})
}
