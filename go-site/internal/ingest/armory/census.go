package armory

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strconv"
	"strings"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/worker/feed"
)

// storeCensusSource ports armory_census_add for this incoming profile only.
// Identity is resolved by the caller first; aggregates are exclusively worker-owned.
func storeCensusSource(ctx context.Context, tx pgx.Tx, r Result, p map[string]any, id int64) error {
	var checked bool
	characterID := source.Int(p["id"])
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.armory_census_checked WHERE source_game=$1 AND region=$2 AND character_id=$3)`, r.Source, r.Region, characterID).Scan(&checked); err != nil || checked {
		return err
	}
	name, realm := source.Text(p["name"]), r.Realm
	faction, race, cls := source.Text(source.Map(p["faction"])["name"]), source.Text(source.Map(p["race"])["name"]), source.Map(p["character_class"])
	class := map[int64]string{1: "WARRIOR", 2: "PALADIN", 3: "HUNTER", 4: "ROGUE", 5: "PRIEST", 6: "DEATHKNIGHT", 7: "SHAMAN", 8: "MAGE", 9: "WARLOCK", 10: "MONK", 11: "DRUID", 12: "DEMONHUNTER", 13: "EVOKER"}[source.Int(cls["id"])]
	tag := map[string]string{"retail": "retail", "mop-classic": "mop-classic", "classic-progression": "tbc-anniversary", "classic": "classic-era", "sod": "sod", "hardcore": "hardcore", "forever": "forever"}[r.Source]
	if r.Source == "forever" {
		name = fullName(p)
		kind := map[string]string{"Normal": "PvE", "PvP": "PvP", "Roleplay": "RP", "Roleplay PvP": "RP PvP"}[source.Text(source.Map(p["ruleset"])["name"])]
		if kind == "" {
			return nil
		}
		realm = "CAMWOW " + strings.ToUpper(r.Region) + "0 Realm 0 " + kind
	}
	if tag == "" || class == "" || race == "" || name == "" || realm == "" || (faction != "Alliance" && faction != "Horde") {
		return nil
	}
	// Probe incoming name keys, including legacy rows not yet walked by the bridge.
	var known bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM marketlens_import.characters c LEFT JOIN marketlens_import.census_collection_realms cr ON cr.game=c.game WHERE c.source_game=$1 AND lower(c.name)=lower($2) AND ($1='forever' OR wc.realm_key(c.realm)=wc.realm_key($3)) AND (cr.region=$4 OR cr.region IS NULL))`, r.Source, name, realm, r.Region).Scan(&known); err != nil {
		return err
	}
	added := false
	if !known {
		game := "realm:" + r.Region + ":" + tag + ":" + realm + "-" + faction
		if r.Source != "forever" {
			var existingGame, existingRealm string
			err := tx.QueryRow(ctx, `SELECT cr.game,cr.realm_name FROM marketlens_import.census_collection_realms cr JOIN marketlens_import.datasets d USING(game) WHERE d.source_game=$1 AND cr.region=$2 AND wc.realm_key(cr.realm_name)=wc.realm_key($3) AND right(cr.game,length($4)+1)='-'||$4 ORDER BY cr.game LIMIT 1`, r.Source, r.Region, realm, faction).Scan(&existingGame, &existingRealm)
			if err != nil && err != pgx.ErrNoRows {
				return err
			}
			if err == nil {
				game, realm = existingGame, existingRealm
			}
		}
		var slug string
		if err := tx.QueryRow(ctx, `SELECT lower(regexp_replace($1,'[[:space:]''-]','','g'))`, realm).Scan(&slug); err != nil {
			return err
		}
		key := r.Source + ":" + slug + ":" + strings.ToLower(name)
		stamp := r.FetchedAt.Unix()
		if login := source.Int(p["last_login_timestamp"]); login > 0 {
			stamp = login / 1000
		}
		if stamp <= 0 {
			return fmt.Errorf("invalid Armory census timestamp")
		}
		guild := strings.TrimSpace(source.Text(source.Map(p["guild"])["name"]))
		if r.Source != "forever" && guild != "" {
			gr := source.Text(source.Map(source.Map(p["guild"])["realm"])["name"])
			if gr != "" {
				var same bool
				if err := tx.QueryRow(ctx, `SELECT wc.realm_key($1)=wc.realm_key($2)`, gr, realm).Scan(&same); err != nil {
					return err
				}
				if !same {
					guild += "-" + gr
				}
			}
		}
		dataset, err := tx.Exec(ctx, `INSERT INTO marketlens_import.datasets(game,source_game,updated_at) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, game, r.Source, r.FetchedAt.UTC().Format("2006-01-02T15:04:05Z"))
		if err != nil {
			return err
		}
		if dataset.RowsAffected() > 0 {
			if _, err = tx.Exec(ctx, `INSERT INTO marketlens_import.armory_census_games VALUES($1) ON CONFLICT DO NOTHING`, game); err != nil {
				return err
			}
			if err = feed.Emit(ctx, tx, "collection", r.Source, []string{game}); err != nil {
				return err
			}
		}
		// Column list remains compatible with the live source schema.
		row, err := tx.Exec(ctx, `INSERT INTO marketlens_import.characters(game,source_game,character_key,full_name,name,realm,guild,level,race,class,class_file,zone,first_seen,last_seen,seen_count) VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9,$10,$11,NULL,$12,$12,1) ON CONFLICT DO NOTHING`, game, r.Source, key, name+"-"+realm, name, realm, guild, p["level"], race, cls["name"], class, stamp)
		if err != nil {
			return err
		}
		if row.RowsAffected() > 0 {
			if _, err = tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_character_identity(game,source_game,character_key,identity_id) VALUES($1,$2,$3,$4) ON CONFLICT(game,source_game,character_key) DO UPDATE SET identity_id=excluded.identity_id WHERE ingest_character_identity.identity_id IS DISTINCT FROM excluded.identity_id`, game, r.Source, key, id); err != nil {
				return err
			}
			if _, err = source.Upsert(ctx, tx, "census_collection_realms", []string{"game"}, map[string]any{"game": game, "source_game": r.Source, "region": r.Region, "realm_id": nil, "realm_name": realm, "faction": faction}, ""); err != nil {
				return err
			}
			if err = feed.Emit(ctx, tx, "character", r.Source, []string{strconv.FormatInt(id, 10)}); err != nil {
				return err
			}
			if err = feed.Emit(ctx, tx, "collection", r.Source, []string{game}); err != nil {
				return err
			}
			added = true
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.armory_census_checked VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, r.Source, r.Region, characterID, added, r.FetchedAt)
	return err
}
