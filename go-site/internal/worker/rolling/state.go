// Package rolling maintains exact per-identity UTC calendar-day memberships.
// Importers emit changed identities; they never compete for these counters.
package rolling

import (
	"math/bits"
	"sort"
	"time"
)

const Consumer = "rolling_activity"

// Day is the UTC day containing t. An N-day window includes [D-N+1,D].
func Day(t time.Time) int { return int(t.UTC().Unix() / 86400) }

type Scope struct{ Edition, Kind, Key string }

// Evidence contains deduplicable observed days, not sighting frequencies.
// First is the earliest still-valid authoritative observation, including days
// outside the rolling horizon. It can move forwards after a correction/deletion.
type Evidence struct {
	Scope Scope
	First int
	Days  []int
}

// State's bitmap is relative to Last; bit i means observed on Last-i.
// At most 60 days are needed, including both 30-day comparison intervals.
// First retains exact lifetime membership without retaining all sighting days.
type State struct {
	First, Last       int
	Days              uint64
	Flags             int16
	Min7, Min30, Next *int
}

const (
	now7 int16 = 1 << iota
	prior7
	now30
	prior30
	now60
	lifetime
	priorLifetime
)

func pointer(v int) *int { return &v }

func Build(e Evidence, today int) *State {
	first := e.First
	if first > today {
		first = 0
	}
	for _, d := range e.Days {
		if d > 0 && d <= today && (first <= 0 || d < first) {
			first = d
		}
	}
	if first <= 0 {
		return nil
	}
	st := &State{First: first}
	days := append(append([]int(nil), e.Days...), first)
	for _, d := range days {
		if d <= today && d >= today-59 && d > st.Last {
			st.Last = d
		}
	}
	for _, d := range days {
		if d <= st.Last && d >= st.Last-59 && d >= today-59 {
			st.Days |= uint64(1) << uint(st.Last-d)
		}
	}
	st.Evaluate(today)
	return st
}

func (s *State) effectiveDays(today int) uint64 {
	effective := s.Days
	shift := today - s.Last
	if shift >= 60 {
		effective = 0
	} else if shift > 0 {
		effective <<= uint(shift)
	} else if shift < 0 {
		// Only used defensively after a backwards test clock. Production UTC never
		// reactivates evidence previously rejected as future input.
		if -shift >= 60 {
			effective = 0
		} else {
			effective >>= uint(-shift)
		}
	}
	return effective & ((1 << 60) - 1)
}

func (s *State) contributionAt(today int) (flags int16, min7, min30 int) {
	effective := s.effectiveDays(today)
	flags = lifetime
	if w := effective & 127; w != 0 {
		flags |= now7
		min7 = today - (63 - bits.LeadingZeros64(w))
	}
	if (effective>>7)&127 != 0 {
		flags |= prior7
	}
	if w := effective & ((1 << 30) - 1); w != 0 {
		flags |= now30
		min30 = today - (63 - bits.LeadingZeros64(w))
	}
	if (effective>>30)&((1<<30)-1) != 0 {
		flags |= prior30
	}
	if effective&((1<<60)-1) != 0 {
		flags |= now60
	}
	if s.First <= today-30 {
		flags |= priorLifetime
	}
	return
}

func (s *State) Evaluate(today int) {
	flags, min7, min30 := s.contributionAt(today)
	s.Flags = flags
	s.Min7 = nil
	s.Min30 = nil
	s.Next = nil
	if min7 > 0 {
		s.Min7 = pointer(min7)
	}
	if min30 > 0 {
		s.Min30 = pointer(min30)
	}
	// Earliest current-window observations determine actual cohort changes.
	// Current 60-day membership expires only when the latest observation leaves.
	// Overlapping older observations must not create no-op expiration writes.
	setNext := func(d int) {
		if d > today && (s.Next == nil || d < *s.Next) {
			s.Next = pointer(d)
		}
	}
	setNext(s.First + 30)
	if min7 > 0 {
		setNext(min7 + 7)
	}
	if min30 > 0 {
		setNext(min30 + 30)
	}
	effective := s.effectiveDays(today)
	if effective != 0 {
		setNext(today - bits.TrailingZeros64(effective) + 60)
	}
	// An inactive prior window can activate only when its current-window
	// minimum leaves, already scheduled above. For an active prior window, find
	// the first gap before an earlier known deadline. At most 60 bit operations
	// are needed; no per-day arrays, sorting or source reads are involved.
	for _, window := range []struct {
		span int
		flag int16
	}{{7, prior7}, {30, prior30}} {
		if flags&window.flag == 0 {
			continue
		}
		mask := uint64(1<<window.span) - 1
		for offset := 1; offset <= window.span*2; offset++ {
			if s.Next != nil && today+offset >= *s.Next {
				break
			}
			if ((effective<<uint(offset))>>uint(window.span))&mask == 0 {
				setNext(today + offset)
				break
			}
		}
	}
}

type Counts [7]int64

func (s *State) counts() Counts {
	var c Counts
	if s != nil {
		for i := range c {
			if s.Flags&(1<<i) != 0 {
				c[i] = 1
			}
		}
	}
	return c
}

type cohort struct {
	span string
	day  int
}

func (s *State) cohorts() map[cohort]int64 {
	out := map[cohort]int64{}
	if s == nil {
		return out
	}
	out[cohort{"all", s.First}] = 1
	if s.Min7 != nil {
		out[cohort{"7", *s.Min7}] = 1
	}
	if s.Min30 != nil {
		out[cohort{"30", *s.Min30}] = 1
	}
	// Retain only the last 60 observed UTC days. These per-day chart bins are
	// never summed to compute any rolling unique metric.
	for b := s.Days; b != 0; {
		bit := bits.TrailingZeros64(b)
		b &= b - 1
		out[cohort{"day", s.Last - bit}] = 1
	}
	return out
}

func same(a, b *State) bool {
	if a == nil || b == nil {
		return a == b
	}
	eq := func(x, y *int) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	return a.First == b.First && a.Last == b.Last && a.Days == b.Days && a.Flags == b.Flags && eq(a.Min7, b.Min7) && eq(a.Min30, b.Min30) && eq(a.Next, b.Next)
}

func mergeEvidence(in []Evidence, today int) []Evidence {
	by := map[Scope]*Evidence{}
	for _, e := range in {
		state := Build(e, today)
		if state == nil {
			continue
		}
		e.First = state.First
		r := by[e.Scope]
		if r == nil {
			r = &Evidence{Scope: e.Scope, First: e.First}
			by[e.Scope] = r
		}
		if e.First < r.First {
			r.First = e.First
		}
		r.Days = append(r.Days, e.Days...)
		r.Days = append(r.Days, e.First)
	}
	out := make([]Evidence, 0, len(by))
	for _, e := range by {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return scopeLess(out[i].Scope, out[j].Scope) })
	return out
}

func scopeLess(a, b Scope) bool {
	if a.Edition != b.Edition {
		return a.Edition < b.Edition
	}
	if a.Kind != b.Kind {
		return a.Kind < b.Kind
	}
	return a.Key < b.Key
}
