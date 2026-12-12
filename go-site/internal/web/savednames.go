package web

import (
	"context"
	"log"
	"sync"
	"time"

	"wowcensus.io/go-site/internal/store"
)

// savedNames keeps each edition's canonical item names (store.SavedItemNames,
// an indexed read of wc_serve.item_name) in memory. An edition is loaded only
// when a route needs it and is reloaded after ten minutes. A missing name is
// unknown; this cache never falls back to scanning auction snapshots.
type savedNames struct {
	mu      sync.Mutex
	entries map[string]*savedNamesEntry
}

type savedNamesEntry struct {
	ready  chan struct{}
	names  map[int64]string
	err    error
	loaded time.Time
}

func (sn *savedNames) load(st *store.Store, source string) *savedNamesEntry {
	e := &savedNamesEntry{ready: make(chan struct{}), loaded: time.Now()}
	go func() {
		t0 := time.Now()
		e.names, e.err = st.SavedItemNames(context.Background(), source)
		close(e.ready)
		if e.err != nil {
			log.Printf("saved item names %s: %v", source, e.err)
			return
		}
		log.Printf("saved item names %s: %d in %s", source, len(e.names), time.Since(t0).Round(time.Millisecond))
		sn.mu.Lock()
		sn.entries[source] = e
		sn.mu.Unlock()
	}()
	return e
}

// get returns the newest loaded names, waiting only for the first load of a source.
func (sn *savedNames) get(ctx context.Context, st *store.Store, source string) (map[int64]string, error) {
	sn.mu.Lock()
	if sn.entries == nil {
		sn.entries = map[string]*savedNamesEntry{}
	}
	e := sn.entries[source]
	if e == nil || time.Since(e.loaded) >= 10*time.Minute {
		e = sn.load(st, source)
		sn.entries[source] = e
	}
	sn.mu.Unlock()
	select {
	case <-e.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if e.err != nil {
		sn.mu.Lock()
		if sn.entries[source] == e {
			delete(sn.entries, source)
		}
		sn.mu.Unlock()
	}
	return e.names, e.err
}
