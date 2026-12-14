package web

import "time"

type discoveryEdition struct {
	Name  string
	Count int64
}
type discoverySnapshot struct {
	Total     int64
	Date, ISO string
	Editions  []discoveryEdition
}

func discoveryForHome(stamp time.Time, counts map[string]int64) *discoverySnapshot {
	if stamp.IsZero() || len(counts) != len(editionOrder) {
		return nil
	}
	d := &discoverySnapshot{Date: stamp.UTC().Format("Jan 2, 2006"), ISO: stamp.UTC().Format(time.RFC3339)}
	for _, ed := range editionOrder {
		n := counts[ed[0]]
		if n <= 0 {
			return nil
		}
		d.Total += n
		d.Editions = append(d.Editions, discoveryEdition{ed[2], n})
	}
	return d
}
