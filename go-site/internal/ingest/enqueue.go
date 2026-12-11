package ingest

import (
	"context"
	"github.com/jackc/pgx/v5"
	"strings"
)

// EnqueueArmory incrementally replaces the legacy daily whole-inventory seed.
// Existing due times are preserved, so repeated sightings cannot starve a row.
func EnqueueArmory(ctx context.Context, tx pgx.Tx, source, region, realm, name string) error {
	switch source {
	case "retail", "mop-classic", "classic-progression", "classic", "sod", "hardcore", "forever":
	default:
		return nil
	}
	switch region {
	case "us", "eu", "kr", "tw":
	default:
		return nil
	}
	if name == "" {
		return nil
	}
	if source == "forever" {
		if !strings.Contains(name, " ") {
			return nil
		}
		realm = ""
	}
	_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.hourly_armory_queue(source,region,realm,name,realm_key,name_key)
 VALUES($1,$2,$3,$4,lower($3),lower($4)) ON CONFLICT(source,region,realm_key,name_key)
 DO UPDATE SET realm=excluded.realm,name=excluded.name WHERE (hourly_armory_queue.realm,hourly_armory_queue.name) IS DISTINCT FROM (excluded.realm,excluded.name)`, source, region, realm, name)
	return err
}
