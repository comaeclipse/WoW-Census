package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"
	"wowcensus.io/go-site/internal/ingest/blizzard"
)

// ReplayAPI never falls back to a network request on a missing fixture.
var ErrAreaBusy = errors.New("another ingest-area job is running")

type ReplayAPI map[string]blizzard.Response

func (r ReplayAPI) Get(_ context.Context, url string) (blizzard.Response, error) {
	if response, ok := r[url]; ok {
		return response, nil
	}
	return blizzard.Response{}, fmt.Errorf("API replay has no response for requested resource")
}

func (r *Runner) Exclusive(ctx context.Context, run func() error) error {
	conn, err := r.Worker.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	if err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended('wcingest:area:ingest',0))`).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return ErrAreaBusy
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := conn.Exec(cleanup, `SELECT pg_advisory_unlock(hashtextextended('wcingest:area:ingest',0))`); err != nil {
			_ = conn.Conn().Close(cleanup)
		}
	}()
	return run()
}
