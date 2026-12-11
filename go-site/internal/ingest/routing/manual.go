// Package routing turns store-only receiver files into existing source adapters.
package routing

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"strings"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/classicplus"
	"wowcensus.io/go-site/internal/ingest/companion"
	"wowcensus.io/go-site/internal/ingest/inspects"
	"wowcensus.io/go-site/internal/ingest/savedlua"
	"wowcensus.io/go-site/internal/ingest/staging"
)

const Kind = "manual_file_v1"

func Prepare(ctx context.Context, in staging.Submission) ([]ingest.Apply, error) {
	return prepare(ctx, in, companion.Prepare)
}

func Prepared(pool *pgxpool.Pool) ingest.PreparePlan {
	return func(ctx context.Context, in staging.Submission) ([]ingest.Apply, error) {
		return prepare(ctx, in, companion.Prepared(pool))
	}
}

func prepare(ctx context.Context, in staging.Submission, census ingest.PreparePlan) ([]ingest.Apply, error) {
	globals, e := savedlua.Parse(in.Payload)
	if e != nil {
		return nil, e
	}
	if _, ok := globals["ClassicPlus_Database"]; ok {
		in.Edition = "forever"
		return classicplus.Prepare(ctx, in)
	}
	raw, has := globals["WoWCensusDB"]
	if !has {
		raw, has = globals["MarketLensDB"]
	}
	if has {
		edition := ""
		for _, r := range savedlua.T(savedlua.T(raw)["realms"]) {
			game := savedlua.S(savedlua.T(savedlua.T(r)["identity"])["game"])
			client := map[string]string{"retail": "retail", "mop-classic": "classic", "tbc-anniversary": "anniversary", "classic-era": "classic_era", "sod": "classic_era", "hardcore": "classic_era", "forever": "forever", "classic-beta": "forever"}[game]
			if client == "" {
				return nil, fmt.Errorf("manual collection needs edition provenance")
			}
			if edition != "" && edition != client {
				return nil, fmt.Errorf("manual save has multiple client editions")
			}
			edition = client
		}
		if edition == "" {
			return nil, fmt.Errorf("manual save has no collections")
		}
		in.Edition = edition
		return census(ctx, in)
	}
	if _, ok := globals["NameplateInspectDB"]; ok {
		edition := ""
		for _, v := range savedlua.T(globals["NameplateInspectDB"]) {
			r := savedlua.T(v)
			flavor := savedlua.S(r["flavor"])
			client := map[string]string{"retail": "retail", "mop-classic": "classic", "classic": "classic", "tbc-anniversary": "anniversary", "classic-progression": "anniversary", "classic-era": "classic_era", "sod": "classic_era", "hardcore": "classic_era", "forever": "forever", "classic-beta": "forever"}[flavor]
			if flavor == "" {
				client = "forever"
			}
			if client == "" {
				continue
			}
			if edition != "" && edition != client {
				return nil, fmt.Errorf("inspect client provenance conflicts")
			}
			edition = client
		}
		if edition == "" {
			return nil, fmt.Errorf("inspect client provenance missing")
		}
		in.Edition = edition
		return inspects.PrepareClient(ctx, in)
	}
	return nil, fmt.Errorf("manual format needs an explicit adapter and provenance: %s", strings.TrimSpace(in.Filename))
}
