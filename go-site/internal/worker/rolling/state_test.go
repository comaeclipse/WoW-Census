package rolling

import (
	"math/rand"
	"testing"
	"time"
)

func brute(days []int, today int) Counts {
	seen := map[int]bool{}
	first := 0
	for _, d := range days {
		if d > 0 && d <= today {
			seen[d] = true
			if first == 0 || d < first {
				first = d
			}
		}
	}
	var c Counts
	for d := range seen {
		if d >= today-6 {
			c[0] = 1
		}
		if d >= today-13 && d <= today-7 {
			c[1] = 1
		}
		if d >= today-29 {
			c[2] = 1
		}
		if d >= today-59 && d <= today-30 {
			c[3] = 1
		}
		if d >= today-59 {
			c[4] = 1
		}
	}
	if first > 0 {
		c[5] = 1
		if first <= today-30 {
			c[6] = 1
		}
	}
	return c
}

func TestCalendarBoundariesAndQuietExpiration(t *testing.T) {
	day := Day(time.Date(2026, 12, 11, 23, 59, 59, 0, time.UTC))
	days := []int{day - 100, day - 60, day - 59, day - 30, day - 29, day - 14, day - 13, day - 7, day - 6, day, day + 1}
	state := Build(Evidence{First: day - 100, Days: days}, day)
	if state.counts() != brute(days, day) {
		t.Fatal(state.counts(), brute(days, day))
	}
	if *state.Min7 != day-6 || *state.Min30 != day-29 || *state.Next != day+1 {
		t.Fatal(state)
	}
	// No source reads or new observations: deadlines alone reach exact results.
	past := days[:len(days)-1]
	for future := day + 1; future <= day+121; future++ {
		if state.Next != nil && *state.Next <= future {
			state.Evaluate(future)
		}
		if state.counts() != brute(past, future) {
			t.Fatalf("day %d: %v != %v", future, state.counts(), brute(past, future))
		}
	}
	if state.Next != nil {
		t.Fatal("expired identity still scheduled", *state.Next)
	}
	if Day(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)) != day+1 {
		t.Fatal("UTC midnight boundary")
	}
}

func TestRandomExactMembershipAgainstSets(t *testing.T) {
	r := rand.New(rand.NewSource(143))
	const today = 20800
	for trial := 0; trial < 2000; trial++ {
		var days []int
		first := 0
		for i := 0; i < r.Intn(400)+1; i++ {
			d := today - r.Intn(200)
			days = append(days, d, d)
			if first == 0 || d < first {
				first = d
			}
		}
		state := Build(Evidence{First: first, Days: days}, today)
		for d := today; d <= today+120; d++ {
			if state.Next != nil && *state.Next <= d {
				state.Evaluate(d)
			}
			if state.counts() != brute(days, d) {
				t.Fatalf("trial %d day %d: %v != %v", trial, d, state.counts(), brute(days, d))
			}
		}
	}
}

func TestDuplicateSourcesAndUnknownFirst(t *testing.T) {
	scope := Scope{"retail", "edition", ""}
	in := []Evidence{{scope, 20790, []int{20800, 20800}}, {scope, 20780, []int{20799, 20800}}}
	joined := mergeEvidence(in, 20800)
	if len(joined) != 1 {
		t.Fatal(joined)
	}
	if got := Build(joined[0], 20800).counts(); got != (Counts{1, 1, 1, 0, 1, 1, 0}) {
		t.Fatal(got)
	}
	if got := Build(Evidence{Days: []int{20799}}, 20800).counts(); got[0] != 1 || got[5] != 1 {
		t.Fatal(got)
	}
	if Build(Evidence{First: 20801, Days: []int{20801}}, 20800) != nil {
		t.Fatal("future-only input became activity")
	}
}

func TestDeadlinesOnlyScheduleContributionChanges(t *testing.T) {
	const today = 20800
	s := Build(Evidence{First: today - 100, Days: []int{today - 59, today - 58}}, today)
	if s.Next == nil || *s.Next != today+2 {
		t.Fatal("overlapping expiry scheduled a no-op", s.Next)
	}
	r := rand.New(rand.NewSource(831))
	for trial := 0; trial < 2000; trial++ {
		days := []int{today - r.Intn(120)}
		for i := 0; i < 20; i++ {
			days = append(days, today-r.Intn(120))
		}
		state := Build(Evidence{Days: days}, today)
		flags, a, b := state.contributionAt(today)
		want := 0
		for d := today + 1; d <= today+121; d++ {
			f, x, y := state.contributionAt(d)
			if f != flags || x != a || y != b {
				want = d
				break
			}
		}
		if want == 0 && state.Next != nil || want != 0 && (state.Next == nil || *state.Next != want) {
			t.Fatalf("trial=%d deadline=%v want=%d", trial, state.Next, want)
		}
	}
}
