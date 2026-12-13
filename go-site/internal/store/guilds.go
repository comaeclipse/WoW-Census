package store

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Guild roster pages (/<edition>/guilds/<id>/), ported from laragon-php/src/GuildRosters.php and GuildMembership.php.

type GuildMatch struct{ Game, Guild, ID string }

// CensusGuildMatches resolves a guild id (current or pre-merge legacy id) to every census game it covers.
// The id is wc.guild_hash_id(edition, scope, guild). A legacy id is wc.serve_guild_alias.
func (s *Store) CensusGuildMatches(ctx context.Context, source, id string) ([]GuildMatch, error) {
	rows, err := s.db.Query(ctx, `SELECT g.cgame, g.guild, g.id
		FROM wc.serve_guild_game g
		WHERE g.edition = $1 AND g.id = COALESCE(
			(SELECT id FROM wc.serve_guild_id WHERE edition = $1 AND id = $2),
			(SELECT id FROM wc.serve_guild_alias WHERE edition = $1 AND legacy_id = $2 LIMIT 1))`, source, id)
	return collect(rows, err, func(r pgx.Rows) (GuildMatch, error) {
		var m GuildMatch
		return m, r.Scan(&m.Game, &m.Guild, &m.ID)
	})
}

type GuildMemberRow struct {
	Game, Guild                  string
	Ckey, Name                   *string
	Level                        *int64
	Race, ClassFile, Zone, Realm *string
	FirstSeen, LastSeen          *int64
}

// CensusGuildMembers is every character whose latest sighting is in one of the (game, guild) pairs.
// Resolves cgame and guild to wc.word ids first so Postgres uses census_member_s_guild.
func (s *Store) CensusGuildMembers(ctx context.Context, source string, games, guilds []string) ([]GuildMemberRow, error) {
	rows, err := s.db.Query(ctx, `WITH wanted AS (
			SELECT wc_.id AS cgame_id, wc_.w AS cgame, wu.id AS guild_id, wu.w AS guild
			FROM unnest($2::text[], $3::text[]) AS u(cgame, guild)
			JOIN wc.word wc_ ON wc_.w = u.cgame
			JOIN wc.word wu ON wu.w = u.guild
			WHERE u.guild <> ''
		)
		SELECT w.cgame, w.guild, m.character_key, ch.name, m.level::bigint,
			wr.w, wk.w, wz.w, ch.realm, ch.first_seen, m.last_seen
		FROM wanted w
		JOIN wc.census_member_s m
			ON m.edition = $1 AND m.cgame = w.cgame_id AND m.guild = w.guild_id
			AND m.counted AND m.guild IS NOT NULL
		LEFT JOIN wc.word wg ON wg.id = m.game
		LEFT JOIN wc.word wr ON wr.id = m.race
		LEFT JOIN wc.word wk ON wk.id = m.class_file
		LEFT JOIN wc.word wz ON wz.id = m.zone
		LEFT JOIN marketlens_import.characters ch
			ON ch.game = wg.w AND ch.source_game = m.edition AND ch.character_key = m.character_key
		ORDER BY m.level DESC NULLS LAST, ch.name COLLATE "C"`, source, games, guilds)
	return collect(rows, err, func(r pgx.Rows) (GuildMemberRow, error) {
		var m GuildMemberRow
		return m, r.Scan(&m.Game, &m.Guild, &m.Ckey, &m.Name, &m.Level, &m.Race, &m.ClassFile, &m.Zone, &m.Realm, &m.FirstSeen, &m.LastSeen)
	})
}

type CatalogGuild struct{ Region, RealmName, GuildName, Faction string }

func (s *Store) ArmoryGuildCatalog(ctx context.Context, source string) ([]CatalogGuild, error) {
	rows, err := s.db.Query(ctx, `SELECT region, realm_name, guild_name, faction FROM marketlens_import.armory_guild_catalog WHERE source_game=$1`, source)
	return collect(rows, err, func(r pgx.Rows) (CatalogGuild, error) {
		var g CatalogGuild
		return g, r.Scan(&g.Region, &g.RealmName, &g.GuildName, &g.Faction)
	})
}

// GuildIdentity is guild_blizzard_identity(): region, realm key, lower-case name, faction.
type GuildIdentity struct{ Region, RealmKey, NameKey, Faction string }

// OfficialRoster is guild_official_roster(): the newest stored Blizzard roster's members JSON, or "".
func (s *Store) OfficialRoster(ctx context.Context, source, id string, ident *GuildIdentity, foreverSlug, faction string) (string, error) {
	var members string
	var fetched time.Time
	found := false
	var region, realmKey, nameKey, fac *string
	if source != "forever" && ident != nil {
		region, realmKey, nameKey, fac = &ident.Region, &ident.RealmKey, &ident.NameKey, &ident.Faction
	}
	err := s.db.QueryRow(ctx, `SELECT (roster->'members')::text, stored_at FROM marketlens_import.guild_roster_snapshots
		WHERE source_game=$1 AND (guild_id=$2 OR ($3::text IS NOT NULL
			AND substring(roster #>> '{guild,key,href}' from '^https://(us|eu|kr|tw)[.]api[.]blizzard[.]com/')=$3
			AND regexp_replace(lower(roster #>> '{guild,realm,slug}'), '[^[:alnum:]]', '', 'g')=$4
			AND lower(roster #>> '{guild,name}')=$5 AND roster #>> '{guild,faction,name}'=$6))
		  AND roster #>> '{guild,id}' IS NOT NULL AND jsonb_typeof(roster->'members')='array'
		ORDER BY stored_at DESC LIMIT 1`, source, id, region, realmKey, nameKey, fac).Scan(&members, &fetched)
	switch {
	case err == nil:
		found = true
	case err == pgx.ErrNoRows || missingTable(err):
	default:
		return "", err
	}
	if !found && source == "forever" && ident != nil {
		err = s.db.QueryRow(ctx, `SELECT (roster_json->'members')::text, fetched_at FROM marketlens_import.forever_armory_guild_rosters
			WHERE region=$1 AND guild_slug=$2 AND roster_json #>> '{guild,faction,name}'=$3
			ORDER BY fetched_at DESC LIMIT 1`, ident.Region, foreverSlug, faction).Scan(&members, &fetched)
		switch {
		case err == nil:
			found = true
		case err == pgx.ErrNoRows || missingTable(err):
		default:
			return "", err
		}
	}
	if ident != nil {
		var auto string
		var at time.Time
		err = s.db.QueryRow(ctx, `SELECT members::text, fetched_at FROM marketlens_import.blizzard_guild_rosters
			WHERE source_game=$1 AND region=$2 AND realm_key=$3 AND name_key=$4 AND faction=$5`,
			source, ident.Region, ident.RealmKey, ident.NameKey, ident.Faction).Scan(&auto, &at)
		switch {
		case err == nil:
			if !found || at.Unix() > fetched.Unix() {
				members, found = auto, true
			}
		case err == pgx.ErrNoRows || missingTable(err):
		default:
			return "", err
		}
	}
	if !found {
		return "", nil
	}
	return members, nil
}

type RosterRequest struct {
	Region      string `json:"region"`
	CharacterID int64  `json:"character_id"`
	NameKey     string `json:"name_key"`
	RealmKey    string `json:"realm_key"`
}

// RosterActivity is guild_roster_member_activity(): "region:id" -> last activity at or after cutoff.
func (s *Store) RosterActivity(ctx context.Context, source string, req []RosterRequest, cutoff int64) (map[string]int64, error) {
	out := map[string]int64{}
	if len(req) == 0 {
		return out, nil
	}
	forever := source == "forever"
	profile, profileSource, nameRealm := "character_armory_profiles", "AND p.source_game=$2", `AND regexp_replace(lower(ch.realm), '[^[:alnum:]]', '', 'g')=r.realm_key`
	if forever {
		profile, profileSource, nameRealm = "forever_armory_profiles", "AND $2::text IS NOT NULL", ""
	}
	payload, _ := json.Marshal(req)
	// For non-Forever editions, character_key is "<source>:<realm_key>:<name_key>", so a single
	// batched lookup through characters_character_key avoids scanning every realm sharing a name.
	// For WoW: Forever (no stable realms), use the (source_game, lower(name), last_seen DESC) index.
	var q string
	if !forever {
		q = `WITH requested AS (
				SELECT region, character_id, name_key, realm_key,
					$2 || ':' || realm_key || ':' || name_key AS ckey
				FROM jsonb_to_recordset($1::jsonb) r(region text, character_id bigint, name_key text, realm_key text)
			), sighting AS (
				SELECT ch.character_key, marketlens_import.collection_region_at(ch.game, ch.last_seen) AS region,
					max(ch.last_seen) AS last_seen
				FROM marketlens_import.characters ch
				JOIN marketlens_import.datasets d ON d.game=ch.game AND d.source_game=ch.source_game
				WHERE ch.source_game=$2
				  AND ch.character_key = ANY(ARRAY(SELECT ckey FROM requested WHERE realm_key <> ''))
				  AND ch.last_seen>=$3
				GROUP BY 1, 2
			), activity AS (
				SELECT r.region, r.character_id,
					greatest(extract(epoch FROM p.last_login_at), extract(epoch FROM v.last_login_at), s.last_seen)::bigint AS last_seen
				FROM requested r
				LEFT JOIN marketlens_import.` + profile + ` p ON p.region=r.region AND p.character_id=r.character_id ` + profileSource + `
				LEFT JOIN marketlens_import.guild_roster_activity v ON v.source_game=$2 AND v.region=r.region AND v.character_id=r.character_id
				LEFT JOIN sighting s ON s.character_key=r.ckey AND s.region=r.region
			)
			SELECT region, character_id, last_seen FROM activity WHERE last_seen>=$3`
	} else {
		q = `WITH requested AS (
				SELECT * FROM jsonb_to_recordset($1::jsonb) r(region text, character_id bigint, name_key text, realm_key text)
			), activity AS (
				SELECT r.region, r.character_id,
					greatest(extract(epoch FROM p.last_login_at), extract(epoch FROM v.last_login_at), s.last_seen)::bigint AS last_seen
				FROM requested r
				LEFT JOIN marketlens_import.` + profile + ` p ON p.region=r.region AND p.character_id=r.character_id ` + profileSource + `
				LEFT JOIN marketlens_import.guild_roster_activity v ON v.source_game=$2 AND v.region=r.region AND v.character_id=r.character_id
				LEFT JOIN LATERAL (
					SELECT ch.last_seen
					FROM marketlens_import.characters ch
					WHERE ch.source_game=$2 AND lower(ch.name)=r.name_key AND ch.last_seen>=$3
					  AND ch.last_seen > greatest(extract(epoch FROM p.last_login_at),
					      extract(epoch FROM v.last_login_at), '-infinity'::numeric)
					  AND marketlens_import.collection_region_at(ch.game, ch.last_seen)=r.region ` + nameRealm + `
					  AND EXISTS (SELECT 1 FROM marketlens_import.datasets d
					      WHERE d.game=ch.game AND d.source_game=ch.source_game)
					ORDER BY ch.last_seen DESC
					LIMIT 1
				) s ON true
			)
			SELECT region, character_id, last_seen FROM activity WHERE last_seen>=$3`
	}
	rows, err := s.db.Query(ctx, q, string(payload), source, cutoff)
	if err != nil {
		if missingTable(err) {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var region string
		var id, seen int64
		if err := rows.Scan(&region, &id, &seen); err != nil {
			return nil, err
		}
		out[region+":"+strconv.FormatInt(id, 10)] = seen
	}
	return out, rows.Err()
}

type RosterProfile struct {
	CharacterID         int64
	Name                string
	PublicID, RealmSlug *string
	RealmName, Race     *string
	Level, ClassID      *int64
	Login               *float64
}

// RosterProfiles is the stored Armory profile of each roster member.
func (s *Store) RosterProfiles(ctx context.Context, source, region string, ids []int64) (map[int64]RosterProfile, error) {
	out := map[int64]RosterProfile{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows pgx.Rows
	var err error
	if source == "forever" {
		rows, err = s.db.Query(ctx, `SELECT character_id, '', public_id, NULL::text, NULL::text, race_name, level::bigint, class_id::bigint,
				EXTRACT(EPOCH FROM last_login_at)::float8 FROM marketlens_import.forever_armory_profiles WHERE region=$1 AND character_id=ANY($2::bigint[])`,
			region, ids)
	} else {
		rows, err = s.db.Query(ctx, `SELECT character_id, '', public_id, realm_slug, realm_name, race_name, level::bigint, class_id::bigint,
				EXTRACT(EPOCH FROM last_login_at)::float8 FROM marketlens_import.character_armory_profiles
			WHERE source_game=$1 AND region=$2 AND character_id=ANY($3::bigint[])`, source, region, ids)
	}
	list, err := collect(rows, err, scanRosterProfile)
	for _, p := range list {
		out[p.CharacterID] = p
	}
	return out, err
}

func scanRosterProfile(r pgx.Rows) (RosterProfile, error) {
	var p RosterProfile
	return p, r.Scan(&p.CharacterID, &p.Name, &p.PublicID, &p.RealmSlug, &p.RealmName, &p.Race, &p.Level, &p.ClassID, &p.Login)
}

// GuildArmoryProfiles is every Armory profile that names this guild (no stored roster).
func (s *Store) GuildArmoryProfiles(ctx context.Context, source, region, name, faction, home string) ([]RosterProfile, error) {
	rows, err := s.db.Query(ctx, `SELECT 0::bigint, name, public_id, realm_slug, realm_name, race_name, level::bigint, class_id::bigint,
			EXTRACT(EPOCH FROM last_login_at)::float8
		FROM marketlens_import.character_armory_profiles
		WHERE source_game=$1 AND region=$2 AND guild_name=$3 AND faction=$4
			AND regexp_replace(lower(guild_realm_slug), '[^[:alnum:]]', '', 'g')=$5`, source, region, name, faction, home)
	return collect(rows, err, scanRosterProfile)
}

// ForeverCharacterIDs is forever_character_ids(): lower-case full name -> page id.
func (s *Store) ForeverCharacterIDs(ctx context.Context, region string, names []string) (map[string]string, error) {
	out := map[string]string{}
	if len(names) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT lower(full_name), public_id FROM marketlens_import.forever_armory_profiles
		WHERE region=$1 AND public_id IS NOT NULL AND lower(full_name)=ANY($2::text[])`, region, names)
	list, err := collect(rows, err, func(r pgx.Rows) ([2]string, error) {
		var p [2]string
		return p, r.Scan(&p[0], &p[1])
	})
	for _, p := range list {
		out[p[0]] = p[1]
	}
	return out, err
}

// ArmoryCharacterIDs is armory_character_ids() with a guild: lower-case name -> page id, ambiguous names dropped.
func (s *Store) ArmoryCharacterIDs(ctx context.Context, source, realm string, names []string, region *string, guildName string, guildRealmKey *string) (map[string]string, error) {
	out := map[string]string{}
	if len(names) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT lower(name), public_id FROM marketlens_import.character_armory_profiles
		WHERE source_game=$1 AND (lower(realm_name)=lower($2) OR (guild_name=$3 AND ($4::text IS NULL
			OR regexp_replace(lower(guild_realm_slug), '[^[:alnum:]]', '', 'g') = $4)))
		  AND ($5::text IS NULL OR region=$5) AND lower(name)=ANY($6::text[])`, source, realm, guildName, guildRealmKey, region, names)
	list, err := collect(rows, err, func(r pgx.Rows) ([2]*string, error) {
		var p [2]*string
		return p, r.Scan(&p[0], &p[1])
	})
	ambiguous := map[string]bool{}
	for _, p := range list {
		if p[0] == nil || p[1] == nil {
			continue
		}
		if _, ok := out[*p[0]]; ok {
			ambiguous[*p[0]] = true
		} else {
			out[*p[0]] = *p[1]
		}
	}
	for n := range ambiguous {
		delete(out, n)
	}
	return out, err
}

type GuildSpec struct {
	Class string // class name (Forever) or class id as text
	Spec  string
	N     int
}

// ForeverGuildArmorySpecs is forever_guild_armory_specs()'s query: the highest-point tree of each member's active build.
func (s *Store) ForeverGuildArmorySpecs(ctx context.Context, region string, ids []string) ([]GuildSpec, bool, error) {
	rows, err := s.db.Query(ctx, `WITH members AS (
			SELECT p.region, p.character_id, p.class_name,
				(SELECT max(s.snapshot_at) FROM marketlens_import.forever_armory_snapshots s
					WHERE s.region=p.region AND s.character_id=p.character_id) AS snap
			FROM marketlens_import.forever_armory_profiles p WHERE p.region=$1 AND p.public_id=ANY($2::text[])
		), trees AS (
			SELECT t.character_id, m.class_name, t.specialization_name,
				COALESCE(t.spent_points, SUM(t.talent_rank) FILTER (WHERE t.talent_id IS NOT NULL), 0) AS points
			FROM members m JOIN marketlens_import.forever_armory_talents t
				ON t.region=m.region AND t.character_id=m.character_id AND t.snapshot_at=m.snap
			WHERE t.is_active AND t.specialization_name IS NOT NULL
			GROUP BY t.character_id, m.class_name, t.group_index, t.specialization_index,
				t.specialization_id, t.specialization_name, t.spent_points
		), ranked AS (
			SELECT *, DENSE_RANK() OVER (PARTITION BY character_id ORDER BY points DESC) AS tree_rank
			FROM trees WHERE points > 0
		), builds AS (
			SELECT class_name, string_agg(specialization_name, ' / ' ORDER BY specialization_name) AS spec
			FROM ranked WHERE tree_rank=1 GROUP BY character_id, class_name
		)
		SELECT coalesce(class_name,''), spec, COUNT(*)::int AS n FROM builds GROUP BY class_name, spec
		ORDER BY n DESC, class_name, spec`, region, ids)
	if err != nil && missingTable(err) {
		return nil, false, nil
	}
	list, err := collect(rows, err, scanGuildSpec)
	return list, err == nil, err
}

func scanGuildSpec(r pgx.Rows) (GuildSpec, error) {
	var g GuildSpec
	return g, r.Scan(&g.Class, &g.Spec, &g.N)
}

// ClassicGuildArmorySpecs is classic_guild_armory_specs()'s query: class id (as text), active spec or top tree, members.
// public_id is char(12): every branch compares as bpchar so the (source_game,
// public_id) index is used, and keeps the exact text check for malformed IDs.
func (s *Store) ClassicGuildArmorySpecs(ctx context.Context, source string, ids []string) ([]GuildSpec, bool, error) {
	var q string
	switch source {
	case "retail":
		q = `SELECT p.class_id::text, spec.name, COUNT(*)::int AS n
		FROM marketlens_import.character_armory_profiles p
		CROSS JOIN LATERAL (SELECT COALESCE(s.specializations->'active_specialization'->>'name', b.active_spec_name) AS name
			FROM marketlens_import.character_armory_slim s LEFT JOIN marketlens_import.character_armory_builds b USING (source_game,region,character_id,snapshot_at)
			WHERE (s.source_game,s.region,s.character_id)=(p.source_game,p.region,p.character_id)
				AND (s.specializations IS NOT NULL OR b.source_game IS NOT NULL) ORDER BY s.snapshot_at DESC LIMIT 1) spec
		WHERE p.source_game=$1 AND p.public_id=ANY($2::text[]::bpchar[])
			AND p.public_id::text=ANY($2::text[]) AND spec.name IS NOT NULL
		GROUP BY p.class_id,spec.name ORDER BY n DESC,p.class_id,spec.name`
	case "mop-classic":
		// public_id is char(12). Compare as bpchar to use the compound
		// index, then retain the exact text check for malformed IDs.
		q = `SELECT p.class_id::text, spec.name, COUNT(*)::int AS n
		FROM marketlens_import.character_armory_profiles p
		CROSS JOIN LATERAL (SELECT s.specializations_json->'active_specialization'->>'name' AS name
			FROM marketlens_import.character_armory_snapshots s
			WHERE (s.source_game,s.region,s.character_id)=(p.source_game,p.region,p.character_id)
				AND s.specializations_json IS NOT NULL ORDER BY s.snapshot_at DESC LIMIT 1) spec
		WHERE p.source_game=$1 AND p.public_id=ANY($2::text[]::bpchar[])
			AND p.public_id::text=ANY($2::text[]) AND spec.name IS NOT NULL
		GROUP BY p.class_id,spec.name ORDER BY n DESC,p.class_id,spec.name`
	default:
		q = `SELECT p.class_id::text, tree.name, COUNT(*)::int AS n
		FROM marketlens_import.character_armory_profiles p
		CROSS JOIN LATERAL (
			SELECT specializations_json FROM marketlens_import.character_armory_snapshots s
			WHERE (s.source_game,s.region,s.character_id)=(p.source_game,p.region,p.character_id)
				AND s.specializations_json IS NOT NULL ORDER BY s.snapshot_at DESC LIMIT 1
		) snapshot
		LEFT JOIN LATERAL (
			SELECT value FROM jsonb_array_elements(snapshot.specializations_json->'specialization_groups')
				WITH ORDINALITY AS groups(value, position)
			ORDER BY (value->>'is_active'='true') DESC NULLS LAST, position LIMIT 1
		) active_build ON true
		LEFT JOIN LATERAL (
			SELECT COALESCE(value->>'specialization_name',value->'specialization'->>'name') AS name
			FROM jsonb_array_elements(active_build.value->'specializations') WITH ORDINALITY AS trees(value, position)
			WHERE (value->>'spent_points')::int > 0
			ORDER BY (value->>'spent_points')::int DESC, position LIMIT 1
		) tree ON true
		WHERE p.source_game=$1 AND p.public_id=ANY($2::text[]::bpchar[])
			AND p.public_id::text=ANY($2::text[]) AND tree.name IS NOT NULL
		GROUP BY p.class_id,tree.name ORDER BY n DESC,p.class_id,tree.name`
	}
	rows, err := s.db.Query(ctx, q, source, ids)
	if err != nil && missingTable(err) {
		return nil, false, nil
	}
	list, err := collect(rows, err, scanGuildSpec)
	return list, err == nil, err
}

// GuildHasArmoryRefresh is guild_has_armory_refresh() without a time bound.
func (s *Store) GuildHasArmoryRefresh(ctx context.Context, source, id string) (bool, error) {
	var one int
	err := s.db.QueryRow(ctx, `SELECT 1 FROM marketlens_import.guild_roster_snapshots
		WHERE source_game=$1 AND guild_id=$2 AND roster->>'armory_refresh_utc' IS NOT NULL LIMIT 1`, source, id).Scan(&one)
	if err == pgx.ErrNoRows || (err != nil && missingTable(err)) {
		return false, nil
	}
	return err == nil, err
}

type GuildInspect struct {
	Game, Ckey, ClassFile *string
	SpecID                *int
	Nodes                 *string
	CapturedAt            int64
}

// GuildInspects is each member's newest inspection, newest first, plus the edition's newest capture time.
func (s *Store) GuildInspects(ctx context.Context, source string, keys []string) ([]GuildInspect, int64, error) {
	var latest *int64
	if err := s.db.QueryRow(ctx, `SELECT MAX(captured_at) FROM marketlens_import.character_inspects WHERE source_game=$1`, source).Scan(&latest); err != nil {
		if missingTable(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	rows, err := s.db.Query(ctx, `SELECT game, character_key, class_file, raw_spec_id, nodes_json, captured_at FROM (SELECT DISTINCT ON (i.guid) i.guid, i.game, i.character_key, i.class_file, i.raw_spec_id, i.nodes_json, i.captured_at
		FROM marketlens_import.character_inspects i WHERE i.source_game=$1 AND i.character_key=ANY($2::text[])
		ORDER BY i.guid, i.captured_at DESC) x ORDER BY captured_at DESC, guid`, source, keys)
	list, err := collect(rows, err, func(r pgx.Rows) (GuildInspect, error) {
		var g GuildInspect
		return g, r.Scan(&g.Game, &g.Ckey, &g.ClassFile, &g.SpecID, &g.Nodes, &g.CapturedAt)
	})
	var l int64
	if latest != nil {
		l = *latest
	}
	return list, l, err
}

// GuildView used to return the published census_guild_views document. The guild
// pages read wc.census_cnt_guild and wc.census_edition_totals instead.
func (s *Store) GuildView(context.Context, string) (string, string, error) {
	return "", "", nil
}

// GuildViewRow is one realm x faction view of census_guild_views.
type GuildViewRow struct{ Realm, Faction, Data string }

// GuildViews used to return every census_guild_views document. Realm and faction
// panes are built from wc.census_cnt_guild, grouped by cgame.
func (s *Store) GuildViews(context.Context, string) ([]GuildViewRow, error) {
	return nil, nil
}

type RosterSnapshot struct {
	GuildID                               string
	FetchedAt                             time.Time
	Members                               string
	Region, RealmSlug, GuildName, Faction *string
}

// RosterSnapshots is the newest stored Blizzard roster of every guild of an edition.
func (s *Store) RosterSnapshots(ctx context.Context, source string) ([]RosterSnapshot, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (guild_id) guild_id, stored_at, (roster->'members')::text,
			substring(roster #>> '{guild,key,href}' from '^https://(us|eu|kr|tw)[.]api[.]blizzard[.]com/'),
			roster #>> '{guild,realm,slug}', roster #>> '{guild,name}', roster #>> '{guild,faction,name}'
		FROM marketlens_import.guild_roster_snapshots
		WHERE source_game=$1 AND roster #>> '{guild,id}' IS NOT NULL AND jsonb_typeof(roster->'members')='array'
		ORDER BY guild_id, stored_at DESC`, source)
	return collect(rows, err, func(r pgx.Rows) (RosterSnapshot, error) {
		var x RosterSnapshot
		return x, r.Scan(&x.GuildID, &x.FetchedAt, &x.Members, &x.Region, &x.RealmSlug, &x.GuildName, &x.Faction)
	})
}

type ActiveCount struct {
	Region, RealmKey, NameKey, Faction string
	FetchedAt                          *time.Time
	Members                            int
}

// RosterActiveCounts is guild_roster_active_counts() (ok=false when not counted for the cutoff).
func (s *Store) RosterActiveCounts(ctx context.Context, source string, cutoff int64) ([]ActiveCount, bool, error) {
	var at time.Time
	err := s.db.QueryRow(ctx, `SELECT cutoff FROM wc.serve_meta_read WHERE edition=$1`, source).Scan(&at)
	if err == pgx.ErrNoRows || (err != nil && missingTable(err)) || (err == nil && at.Unix() != cutoff) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	rows, err := s.db.Query(ctx, `SELECT region, realm_key, name_key, faction, fetched_at, members FROM wc.serve_roster_read WHERE edition=$1`, source)
	list, err := collect(rows, err, scanActiveCount)
	return list, err == nil, err
}

func scanActiveCount(r pgx.Rows) (ActiveCount, error) {
	var a ActiveCount
	return a, r.Scan(&a.Region, &a.RealmKey, &a.NameKey, &a.Faction, &a.FetchedAt, &a.Members)
}

// ProfileActiveCounts is guild_profile_active_counts() (ok=false when not counted for the cutoff).
func (s *Store) ProfileActiveCounts(ctx context.Context, source string, cutoff int64) ([]ActiveCount, bool, error) {
	var at time.Time
	err := s.db.QueryRow(ctx, `SELECT cutoff FROM wc.serve_meta_read WHERE edition=$1`, source).Scan(&at)
	if err == pgx.ErrNoRows || (err != nil && missingTable(err)) || (err == nil && at.Unix() != cutoff) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	rows, err := s.db.Query(ctx, `SELECT region, realm_key, name_key, faction, NULL::timestamptz, members FROM wc.serve_profile_read WHERE edition=$1`, source)
	list, err := collect(rows, err, scanActiveCount)
	return list, err == nil, err
}

// CensusGuildActive is members seen since 2026-09-23, keyed by cgame and guild.
func (s *Store) CensusGuildActive(ctx context.Context, source string) (map[string]int, error) {
	q := `SELECT cgame, guild, n FROM wc.census_cnt_guild_active WHERE edition = $1 AND n > 0`
	if source == "forever" {
		q = `SELECT scope, guild, n_active FROM wc.census_cnt_guild_scope WHERE edition = $1 AND n_active > 0`
	}
	rows, err := s.db.Query(ctx, q, source)
	list, err := collect(rows, err, func(r pgx.Rows) (GuildCount, error) {
		var g GuildCount
		return g, r.Scan(&g.CGame, &g.Guild, &g.Members)
	})
	out := map[string]int{}
	for _, g := range list {
		out[g.CGame+"\n"+g.Guild] = g.Members
	}
	return out, err
}
