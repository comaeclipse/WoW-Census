package web

import (
	"context"
	"encoding/json"
	"log"
	"time"
)

// storedOr serves a page model the refresher already built. A miss builds it.
func (s *Server) storedOr[T any](key string, load func(context.Context) (T, error)) func(context.Context) (T, error) {
	return func(ctx context.Context) (T, error) {
		if v, ok, err := loadStored[T](ctx, s, key); ok || err != nil {
			return v, err
		}
		return load(ctx)
	}
}

func loadStored[T any](ctx context.Context, s *Server, key string) (T, bool, error) {
	var v T
	raw, ok, err := s.store.ServePage(ctx, key)
	if err != nil || !ok {
		return v, false, err
	}
	if json.Unmarshal(raw, &v) != nil {
		return v, false, nil
	}
	return v, true, nil
}

func savePage[T any](ctx context.Context, s *Server, key string, v T) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.store.PutServePage(ctx, key, raw)
}

// RefreshServePages rebuilds the census, realm, auction and profession models
// off the request path and stores them for the next uncached read.
func (s *Server) RefreshServePages(ctx context.Context) {
	for {
		s.refreshServePages(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Minute):
		}
	}
}

func (s *Server) refreshServePages(ctx context.Context) {
	eds, err := s.store.Editions(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("serve pages: editions: %v", err)
		}
		return
	}
	for _, ed := range eds {
		if ctx.Err() != nil {
			return
		}
		s.storeOne(ctx, "census:"+ed.Key, func(ctx context.Context) (censusPage, error) {
			return s.censusModel(ed)(ctx)
		})
		s.storeOne(ctx, "realms:"+ed.Key, func(ctx context.Context) (realmsModel, error) {
			return s.realmsBuilt(ctx, &ed)
		})
		s.storeOne(ctx, "ah:"+ed.Key, func(ctx context.Context) (ahPage, error) {
			return s.auctionPage(ctx, &ed)
		})
		s.storeOne(ctx, "prof:"+ed.Key, func(ctx context.Context) (professionsBody, error) {
			return s.professionsBody(ctx, &ed)
		})
		s.storeOne(ctx, "combos:"+ed.Key, func(ctx context.Context) (combosBody, error) {
			return s.combosModel(ed)(ctx)
		})
		s.storeOne(ctx, "guilds:"+ed.Key, func(ctx context.Context) (*guildsIndexPage, error) {
			return s.guildsIndexModel(ctx, &ed)
		})
		if talentPages[ed.Key] {
			s.storeOne(ctx, "talents:"+ed.Key, func(ctx context.Context) (talentsPageModel, error) {
				return s.talentsModel(ctx, &ed)
			})
			s.storeOne(ctx, "gear:"+ed.Key, func(ctx context.Context) (gearPageModel, error) {
				return s.gearModel(ctx, &ed)
			})
			s.storeOne(ctx, "classes:"+ed.Key, func(ctx context.Context) (string, error) {
				return s.classesDataModel(ctx, &ed)
			})
			s.storeOne(ctx, "races:"+ed.Key, func(ctx context.Context) (string, error) {
				return s.racesDataModel(ctx, &ed)
			})
		}
		for _, p := range []string{"index", "geography", "combos", "guilds"} {
			page := p
			s.storeOne(ctx, "md:"+ed.Key+":"+page, func(ctx context.Context) (string, error) {
				return s.renderMarkdown(ctx, mdTarget{ed: ed, page: page})
			})
		}
	}
}

func (s *Server) storeOne[T any](ctx context.Context, key string, load func(context.Context) (T, error)) {
	if fresh, err := s.store.ServePageFresh(ctx, key, 240); err == nil && fresh {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	start := time.Now()
	v, err := load(pctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("serve page %s failed after %s: %v", key, time.Since(start).Round(time.Millisecond), err)
		}
		return
	}
	if err := savePage(pctx, s, key, v); err != nil {
		log.Printf("serve page %s store failed: %v", key, err)
		return
	}
	log.Printf("serve page %s stored in %s", key, time.Since(start).Round(time.Millisecond))
}
