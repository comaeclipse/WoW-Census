// Package dungeoncatalog retains original catalog/guide exports by stable scope.
// Serving builds dungeon/boss/loot/guide summaries asynchronously from these sources.
package dungeoncatalog

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/dungeons"
	"wowcensus.io/go-site/internal/ingest/savedlua"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
)

const Kind = "dungeon_catalog_v1"
const SaveKind = "dungeon_sources_v1"

type Capture struct {
	Scope, Format string
	CapturedAt    time.Time
	Bytes         []byte
}

func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	var c Capture
	if e := json.Unmarshal(in.Payload, &c); e != nil {
		return nil, e
	}
	if in.Edition != "forever" || c.Scope == "" || len(c.Scope) > 256 || c.CapturedAt.IsZero() || len(c.Bytes) == 0 || len(c.Bytes) > staging.MaxPayload || (c.Format != "lua" && c.Format != "guide" && c.Format != "json") {
		return nil, fmt.Errorf("catalog requires Forever, stable scope, format and capture time")
	}
	if c.Scope == staging.Hash(c.Bytes) {
		return nil, fmt.Errorf("catalog scope cannot be its file hash")
	}
	if c.Format == "lua" {
		if _, e := savedlua.Parse(c.Bytes); e != nil {
			return nil, e
		}
	}
	if c.Format == "json" && !json.Valid(c.Bytes) {
		return nil, fmt.Errorf("invalid catalog JSON")
	}
	hash := staging.Hash(c.Bytes)
	return []ingest.Apply{func(ctx context.Context, tx pgx.Tx) (int64, error) {
		if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "catalog:"+c.Scope); e != nil {
			return 0, e
		}
		var priorHash, priorFormat string
		var priorAt time.Time
		e := tx.QueryRow(ctx, `SELECT content_sha256,format,captured_at FROM marketlens_import.ingest_dungeon_scopes WHERE edition='forever' AND scope=$1 FOR UPDATE`, c.Scope).Scan(&priorHash, &priorFormat, &priorAt)
		if e != nil && e != pgx.ErrNoRows {
			return 0, e
		}
		if e == nil {
			if !c.CapturedAt.After(priorAt) {
				return 0, nil
			}
			if priorHash == hash && priorFormat == c.Format {
				_, e = tx.Exec(ctx, `UPDATE marketlens_import.ingest_dungeon_scopes SET captured_at=$2 WHERE edition='forever' AND scope=$1`, c.Scope, c.CapturedAt)
				return 0, e
			}
		}
		if _, e := tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_dungeon_documents VALUES($1,$2) ON CONFLICT DO NOTHING`, hash, c.Bytes); e != nil {
			return 0, e
		}
		tag, e := tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_dungeon_scopes VALUES('forever',$1,$2,$3,$4) ON CONFLICT(edition,scope) DO UPDATE SET format=excluded.format,content_sha256=excluded.content_sha256,captured_at=excluded.captured_at WHERE excluded.captured_at>ingest_dungeon_scopes.captured_at AND (ingest_dungeon_scopes.format,ingest_dungeon_scopes.content_sha256) IS DISTINCT FROM (excluded.format,excluded.content_sha256)`, c.Scope, c.Format, hash, c.CapturedAt)
		if e != nil {
			return 0, e
		}
		if tag.RowsAffected() > 0 {
			e = feed.Emit(ctx, tx, "dungeon_catalog", "forever", []string{c.Scope})
		}
		return tag.RowsAffected(), e
	}}, nil
}
func PrepareSave(ctx context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if in.Edition != "forever" || in.AccountID == "" || in.UploadedAt.IsZero() {
		return nil, fmt.Errorf("DungeonJournal requires account and upload provenance")
	}
	globals, e := savedlua.Parse(in.Payload)
	if e != nil {
		return nil, e
	}
	db := savedlua.T(globals["DungeonJournal"])
	if len(db) == 0 {
		return nil, fmt.Errorf("DungeonJournal save required")
	}
	// Scope identifies the install/character, never the content hash.
	who := savedlua.S(db["character"]) + "|" + savedlua.S(db["realm"])
	scope := "journal:" + in.AccountID + ":" + who
	if len(scope) > 256 {
		return nil, fmt.Errorf("journal scope too long")
	}
	b, _ := json.Marshal(Capture{Scope: scope, Format: "lua", CapturedAt: in.UploadedAt, Bytes: in.Payload})
	catalog := in
	catalog.Payload = b
	plans, e := Prepare(ctx, catalog)
	if e != nil {
		return nil, e
	}
	if strings.TrimSpace(savedlua.S(db["character"])) != "" {
		runs, e := dungeons.Prepare(ctx, in)
		if e != nil {
			return nil, e
		}
		plans = append(plans, runs...)
	}
	return plans, nil
}
