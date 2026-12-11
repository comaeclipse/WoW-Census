package armory

import (
	"context"
	"github.com/jackc/pgx/v5"
	"sort"
	"strconv"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
)

func PublicID(sourceGame, region, realm, name string) string {
	scope := strings.ToLower(region + "\n" + realm)
	if sourceGame == "forever" {
		scope = region
	}
	hash := staging.Hash([]byte(sourceGame + "\n" + scope + "\n" + name))
	n, _ := strconv.ParseUint(hash[:13], 16, 64)
	return strconv.FormatUint(100000000000+n%900000000000, 10)
}

func storeForever(ctx context.Context, tx pgx.Tx, in staging.Submission, r Result, p map[string]any, id int64, changed bool) (int64, error) {
	characterID := source.Int(p["id"])
	full := fullName(p)
	var oldArmory int64
	var oldIdentity *int64
	var previous time.Time
	err := tx.QueryRow(ctx, `SELECT character_id,identity_id,fetched_at FROM marketlens_import.forever_armory_profiles WHERE region=$1 AND lower(full_name)=lower($2) AND character_id<>$3 FOR UPDATE`, r.Region, full, characterID).Scan(&oldArmory, &oldIdentity, &previous)
	if err != nil && err != pgx.ErrNoRows {
		return 0, err
	}
	if err == nil {
		previousID := id
		if oldIdentity != nil {
			previousID = *oldIdentity
		}
		if _, err = tx.Exec(ctx, `INSERT INTO marketlens_import.armory_identity_collision(edition,region,public_id,old_armory_id,new_armory_id,old_identity,new_identity,submission) VALUES('forever',$1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, r.Region, r.PublicID, oldArmory, characterID, previousID, id, in.ID); err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM marketlens_import.forever_armory_profiles WHERE region=$1 AND character_id=$2 AND fetched_at<$3`, r.Region, oldArmory, r.FetchedAt); err != nil {
			return 0, err
		}
		for _, kind := range []string{"character", "armory_profile"} {
			if err = feed.Emit(ctx, tx, kind, "forever", []string{strconv.FormatInt(previousID, 10), strconv.FormatInt(id, 10)}); err != nil {
				return 0, err
			}
		}
	}
	if !changed {
		// Hash equality does not imply identity equality after a shared name move.
		_, err := tx.Exec(ctx, `UPDATE marketlens_import.forever_armory_profiles SET checked_at=$3,identity_id=$4
          WHERE region=$1 AND character_id=$2 AND COALESCE(checked_at,fetched_at)<$3`, r.Region, characterID, r.FetchedAt, id)
		// The forward identity trigger emits both owners for every profile kind.
		return 0, err
	}
	ruleset, cls, race, guild := source.Map(p["ruleset"]), source.Map(p["character_class"]), source.Map(p["race"]), source.Map(p["guild"])
	slug := source.Text(p["slug"])
	if slug == "" {
		slug = r.Slug
	}
	row := map[string]any{"region": r.Region, "character_id": characterID, "name": p["name"], "surname": p["surname"], "full_name": full, "slug": slug, "ruleset_id": ruleset["id"], "ruleset_name": ruleset["name"], "level": p["level"], "class_id": cls["id"], "class_name": cls["name"], "race_id": race["id"], "race_name": race["name"], "faction": source.Map(p["faction"])["name"], "gender": source.Map(p["gender"])["name"], "guild_id": guild["id"], "guild_name": guild["name"], "guild_slug": guild["slug"], "average_item_level": p["average_item_level"], "equipped_item_level": p["equipped_item_level"], "achievement_points": p["achievement_points"], "last_login_at": source.Login(p["last_login_timestamp"]), "fetched_at": r.FetchedAt, "checked_at": r.FetchedAt, "run_id": r.RunID, "profile_json": string(r.Profile), "identity_id": id, "public_id": PublicID("forever", r.Region, "", strings.ToLower(full)), "content_sha256": source.Hash(p)}
	rows, err := source.Upsert(ctx, tx, "forever_armory_profiles", []string{"region", "character_id"}, row, "excluded.fetched_at>COALESCE(forever_armory_profiles.checked_at,forever_armory_profiles.fetched_at)")
	if err != nil {
		return 0, err
	}
	if source.Int(p["level"]) >= 10 {
		_, err = tx.Exec(ctx, `INSERT INTO marketlens_import.ingest_profession_queue(region,character_id,name,slug) VALUES($1,$2,$3,$4) ON CONFLICT(region,character_id) DO UPDATE SET name=excluded.name,slug=excluded.slug WHERE (ingest_profession_queue.name,ingest_profession_queue.slug) IS DISTINCT FROM (excluded.name,excluded.slug)`, r.Region, characterID, full, slug)
	}
	return rows, err
}

func storeEquipmentAndTalents(ctx context.Context, tx pgx.Tx, r Result, characterID int64) error {
	if raw := r.Endpoints["equipment"]; len(raw) > 0 {
		doc, err := source.Object(raw)
		if err != nil {
			return err
		}
		items := map[int64]map[string]any{}
		for _, value := range source.Array(doc["equipped_items"]) {
			item := source.Map(value)
			itemID := source.Int(source.Map(item["item"])["id"])
			if itemID <= 0 {
				continue
			}
			if _, exists := items[itemID]; !exists || r.Source == "forever" {
				items[itemID] = item
			}
		}
		ids := make([]int64, 0, len(items))
		for id := range items {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		for _, itemID := range ids {
			item := items[itemID]
			if r.Source == "forever" {
				_, err = source.Upsert(ctx, tx, "forever_armory_items", []string{"item_id"}, map[string]any{"item_id": itemID, "seen_at": r.FetchedAt, "item_json": source.JSON(item)}, "excluded.seen_at>=forever_armory_items.seen_at")
			} else {
				_, err = source.Upsert(ctx, tx, "character_armory_items", []string{"source_game", "region", "character_id", "snapshot_at", "item_id"}, map[string]any{"source_game": r.Source, "region": r.Region, "character_id": characterID, "snapshot_at": r.FetchedAt, "item_id": itemID, "item_json": source.JSON(item)}, "")
			}
			if err != nil {
				return err
			}
		}
	}
	if r.Source != "forever" {
		return nil
	}
	raw := r.Endpoints["specializations"]
	if len(raw) == 0 {
		return nil
	}
	doc, err := source.Object(raw)
	if err != nil {
		return err
	}
	for gi, value := range source.Array(doc["specialization_groups"]) {
		group := source.Map(value)
		active, _ := group["is_active"].(bool)
		for si, value := range source.Array(group["specializations"]) {
			spec := source.Map(value)
			info := source.Map(spec["specialization"])
			talents := source.Array(spec["talents"])
			if len(talents) == 0 {
				talents = []any{map[string]any{}}
			}
			for ti, value := range talents {
				talent := source.Map(value)
				talentInfo := source.Map(talent["talent"])
				spell := source.Map(source.Map(talent["spell_tooltip"])["spell"])
				name := spec["specialization_name"]
				if name == nil {
					name = info["name"]
				}
				row := map[string]any{"region": r.Region, "character_id": characterID, "snapshot_at": r.FetchedAt, "group_index": gi, "specialization_index": si, "is_active": active, "specialization_id": info["id"], "specialization_name": name, "spent_points": spec["spent_points"], "talent_index": ti, "talent_id": talentInfo["id"], "talent_name": talentInfo["name"], "talent_rank": talent["talent_rank"], "spell_id": spell["id"], "talent_json": source.JSON(talent)}
				if _, err = source.Upsert(ctx, tx, "forever_armory_talents", []string{"region", "character_id", "snapshot_at", "group_index", "specialization_index", "talent_index"}, row, ""); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
