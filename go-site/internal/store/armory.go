package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Armory character pages read production's typed Armory tables (schema marketlens_import), with the
// same queries as laragon-php/src/ForeverCharacters.php and ArmoryCharacters.php.

// ArmoryProfile is one character_armory_profiles / forever_armory_profiles row.
type ArmoryProfile struct {
	Region       string
	CharacterID  int64
	PublicID     string
	Slug         string
	Name         string // Forever: full name (name + surname); other editions: name
	First        string
	Level        *int
	ClassID      int
	ClassName    string
	RaceName     string
	Faction      string
	Gender       string
	Guild        string
	Ruleset      string // Forever ruleset name; other editions: realm name
	RealmName    string
	ItemLevel    *int
	Achievements int
	LastLogin    *time.Time
}

// ArmorySnapshot holds each Armory endpoint's newest stored response (JSON text, empty when unknown).
type ArmorySnapshot struct {
	At                                                 time.Time
	Profile, Specs, Equipment, Statistics, Professions string
	Achievements, Reputations, PvP, Media, Titles      string
	Mounts, Pets                                       string
}

// ArmoryGear is one equipped item from the typed gear tables.
type ArmoryGear struct {
	SlotType, SlotName string
	ItemID             int
	ItemLevel          *int
	Enchants           []string
	Name, Quality      string
	InventoryType      string
	Subclass           *string
	Lines              []string
}

type ArmoryTalent struct {
	Group, Spec int
	Active      bool
	SpecName    string
	Spent       *int
	TalentJSON  string
	TalentName  string
	TalentRank  *int
	SpellName   string
	Description string
	HasTalent   bool
}

type ArmoryProfession struct {
	Kind, Profession, Tier string
	Skill, Max, Recipes    int
}

type ArmoryCharacter struct {
	Source         string
	Profile        ArmoryProfile
	Snapshot       ArmorySnapshot
	Gear           []ArmoryGear
	Talents        []ArmoryTalent // Forever only (typed rows)
	Professions    []ArmoryProfession
	HasProfessions bool
	Title          string
	GuildID        string // Forever: census_guilds id when the census knows the guild
}

func nz(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ForeverCharacter loads a WoW: Forever character by its 12-digit page id.
func (s *Store) ForeverCharacter(ctx context.Context, publicID string) (*ArmoryCharacter, error) {
	c := &ArmoryCharacter{Source: "forever"}
	p := &c.Profile
	var slug, surname, guild, ruleset, gender, race, class, faction *string
	err := s.db.QueryRow(ctx, `SELECT region, character_id, public_id, slug, name, full_name, level, coalesce(class_id,0), class_name,
			race_name, faction, gender, guild_name, ruleset_name, equipped_item_level, coalesce(achievement_points,0), last_login_at
		FROM marketlens_import.forever_armory_profiles WHERE public_id=$1 ORDER BY fetched_at DESC LIMIT 1`, publicID).Scan(
		&p.Region, &p.CharacterID, &p.PublicID, &slug, &p.First, &surname, &p.Level, &p.ClassID, &class,
		&race, &faction, &gender, &guild, &ruleset, &p.ItemLevel, &p.Achievements, &p.LastLogin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.Slug, p.Name, p.ClassName, p.RaceName, p.Faction, p.Gender, p.Guild, p.Ruleset =
		nz(slug), nz(surname), nz(class), nz(race), nz(faction), nz(gender), nz(guild), nz(ruleset)
	if p.Name == "" {
		p.Name = p.First
	}

	// Each endpoint's newest stored response: collector runs may refresh only some endpoints.
	rows, err := s.db.Query(ctx, `SELECT snapshot_at, profile_json::text, specializations_json::text, equipment_json::text,
			statistics_json::text, professions_json::text, achievements_json::text, reputations_json::text, pvp_summary_json::text,
			character_media_json::text, titles_json::text, mounts_json::text, hunter_pets_json::text
		FROM marketlens_import.forever_armory_snapshots WHERE region=$1 AND character_id=$2 ORDER BY snapshot_at DESC`, p.Region, p.CharacterID)
	if err != nil {
		return nil, err
	}
	n := 0
	for rows.Next() {
		var at time.Time
		var f [12]*string
		if err := rows.Scan(&at, &f[0], &f[1], &f[2], &f[3], &f[4], &f[5], &f[6], &f[7], &f[8], &f[9], &f[10], &f[11]); err != nil {
			rows.Close()
			return nil, err
		}
		sn := &c.Snapshot
		if n == 0 {
			sn.At = at
		}
		dst := []*string{&sn.Profile, &sn.Specs, &sn.Equipment, &sn.Statistics, &sn.Professions, &sn.Achievements,
			&sn.Reputations, &sn.PvP, &sn.Media, &sn.Titles, &sn.Mounts, &sn.Pets}
		for i, v := range f {
			if *dst[i] == "" && v != nil && *v != "null" {
				*dst[i] = *v
			}
		}
		n++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrNotFound
	}

	// Raw equipment and talents are dropped on write: rebuild from the typed rows.
	if c.Snapshot.Equipment == "" {
		if c.Gear, err = s.armoryGear(ctx, `SELECT g.slot_type, g.slot_name, g.item_id, g.ilvl, coalesce(g.enchants, '{}'), v.name, v.quality,
				v.inventory_type, v.subclass, coalesce(v.lines, '{}')
			FROM marketlens_import.forever_armory_gear g JOIN marketlens_import.forever_armory_item_variants v USING (variant_id)
			WHERE g.region=$1 AND g.character_id=$2 ORDER BY g.ord`, p.Region, p.CharacterID); err != nil {
			return nil, err
		}
	}
	if c.Snapshot.Specs == "" {
		trows, err := s.db.Query(ctx, `SELECT t.group_index, t.specialization_index, coalesce(t.is_active,false), coalesce(t.specialization_name,''),
				t.spent_points, coalesce(t.talent_json::text,''), t.talent_id IS NOT NULL OR t.spell_id IS NOT NULL,
				coalesce(t.talent_name,''), t.talent_rank, coalesce(x.spell_name,''), coalesce(x.description,'')
			FROM marketlens_import.forever_armory_talents t LEFT JOIN marketlens_import.forever_talent_tooltips x ON x.tooltip_id = t.tooltip_id
			WHERE t.region=$1 AND t.character_id=$2
			  AND t.snapshot_at=(SELECT max(snapshot_at) FROM marketlens_import.forever_armory_talents WHERE region=$1 AND character_id=$2)
			ORDER BY t.group_index, t.specialization_index, t.talent_index`, p.Region, p.CharacterID)
		if err != nil {
			return nil, err
		}
		c.Talents, err = pgx.CollectRows(trows, func(r pgx.CollectableRow) (ArmoryTalent, error) {
			var t ArmoryTalent
			err := r.Scan(&t.Group, &t.Spec, &t.Active, &t.SpecName, &t.Spent, &t.TalentJSON, &t.HasTalent, &t.TalentName,
				&t.TalentRank, &t.SpellName, &t.Description)
			return t, err
		})
		if err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (s *Store) armoryGear(ctx context.Context, sql string, args ...any) ([]ArmoryGear, error) {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ArmoryGear, error) {
		var g ArmoryGear
		var slotType, slotName, name, quality, inv *string
		err := r.Scan(&slotType, &slotName, &g.ItemID, &g.ItemLevel, &g.Enchants, &name, &quality, &inv, &g.Subclass, &g.Lines)
		g.SlotType, g.SlotName, g.Name, g.Quality, g.InventoryType = nz(slotType), nz(slotName), nz(name), nz(quality), nz(inv)
		return g, err
	})
}

// ForeverGuildKnown reports whether the census has the guild with this id.
func (s *Store) CensusGuildKnown(ctx context.Context, source, id string) (bool, error) {
	var x int
	err := s.db.QueryRow(ctx, `SELECT 1 FROM (
		SELECT id FROM wc.serve_guild_id WHERE edition=$1 AND id=$2
		UNION ALL
		SELECT id FROM wc.serve_guild_alias WHERE edition=$1 AND legacy_id=$2
	) g LIMIT 1`, source, id).Scan(&x)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// EditionCharacter loads another edition's character by its 12-digit page id.
func (s *Store) EditionCharacter(ctx context.Context, source, publicID string) (*ArmoryCharacter, error) {
	c := &ArmoryCharacter{Source: source}
	p := &c.Profile
	var slug, realm, guild, gender, race, class, faction *string
	err := s.db.QueryRow(ctx, `SELECT region, character_id, public_id::text, name_slug, name, level, coalesce(class_id,0), class_name, race_name,
			faction, gender, guild_name, realm_name, equipped_item_level, coalesce(achievement_points,0), last_login_at
		FROM marketlens_import.character_armory_profiles WHERE source_game=$1 AND public_id=$2 ORDER BY fetched_at DESC LIMIT 1`,
		source, publicID).Scan(&p.Region, &p.CharacterID, &p.PublicID, &slug, &p.Name, &p.Level, &p.ClassID, &class, &race,
		&faction, &gender, &guild, &realm, &p.ItemLevel, &p.Achievements, &p.LastLogin)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.Slug, p.ClassName, p.RaceName, p.Faction, p.Gender, p.Guild, p.RealmName =
		nz(slug), nz(class), nz(race), nz(faction), nz(gender), nz(guild), nz(realm)
	p.First, p.Ruleset = p.Name, p.RealmName

	// Retail keeps its talents in the slim copy or typed builds; the rest of the details are typed rows.
	specs := `s.specializations_json`
	if source == "retail" {
		specs = `(SELECT COALESCE(sl.specializations, marketlens_import.armory_build_json(sl.source_game,sl.region,sl.character_id,sl.snapshot_at))
			FROM marketlens_import.character_armory_slim sl
			WHERE sl.source_game=s.source_game AND sl.region=s.region AND sl.character_id=s.character_id AND sl.snapshot_at=s.snapshot_at)`
	}
	var f [6]*string
	err = s.db.QueryRow(ctx, `SELECT s.snapshot_at,
			COALESCE(s.statistics_json, marketlens_import.armory_details_json(d,'statistics'))::text,
			COALESCE(s.achievements_json, marketlens_import.armory_details_json(d,'achievements'))::text,
			COALESCE(s.reputations_json, marketlens_import.armory_details_json(d,'reputations'))::text,
			COALESCE(s.pvp_summary_json, marketlens_import.armory_details_json(d,'pvp_summary'))::text,
			COALESCE(s.character_media_json, marketlens_import.armory_details_json(d,'character_media'))::text,
			COALESCE(`+specs+`, s.specializations_json)::text
		FROM marketlens_import.character_armory_snapshots s
		LEFT JOIN marketlens_import.character_armory_details d USING (source_game,region,character_id,snapshot_at)
		WHERE s.source_game=$1 AND s.region=$2 AND s.character_id=$3 ORDER BY s.snapshot_at DESC LIMIT 1`,
		source, p.Region, p.CharacterID).Scan(&c.Snapshot.At, &f[0], &f[1], &f[2], &f[3], &f[4], &f[5])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sn := &c.Snapshot
	sn.Statistics, sn.Achievements, sn.Reputations, sn.PvP, sn.Media, sn.Specs = nz(f[0]), nz(f[1]), nz(f[2]), nz(f[3]), nz(f[4]), nz(f[5])

	key := []any{source, p.Region, p.CharacterID}
	if c.Gear, err = s.armoryGear(ctx, `SELECT g.slot_type, g.slot_name, g.item_id, g.ilvl, coalesce(g.enchants, '{}'), v.name, v.quality,
			v.inventory_type, v.subclass, coalesce(v.lines, '{}')
		FROM marketlens_import.character_armory_gear g JOIN marketlens_import.armory_item_variants v USING (variant_id)
		WHERE g.source_game=$1 AND g.region=$2 AND g.character_id=$3 ORDER BY g.ord`, key...); err != nil {
		return nil, err
	}
	prows, err := s.db.Query(ctx, `SELECT coalesce(kind,''), coalesce(profession,''), coalesce(tier,''), coalesce(skill,0), coalesce(max_skill,0), coalesce(recipes,0)
		FROM marketlens_import.character_armory_profession_tiers
		WHERE source_game=$1 AND region=$2 AND character_id=$3 AND t_ord<=1 ORDER BY kind,p_ord`, key...)
	if err != nil {
		return nil, err
	}
	if c.Professions, err = pgx.CollectRows(prows, func(r pgx.CollectableRow) (ArmoryProfession, error) {
		var x ArmoryProfession
		err := r.Scan(&x.Kind, &x.Profession, &x.Tier, &x.Skill, &x.Max, &x.Recipes)
		return x, err
	}); err != nil {
		return nil, err
	}
	var one int
	switch err := s.db.QueryRow(ctx, `SELECT 1 FROM marketlens_import.character_armory_profession_chars WHERE source_game=$1 AND region=$2 AND character_id=$3`, key...).Scan(&one); {
	case err == nil:
		c.HasProfessions = true
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	var title *string
	if err := s.db.QueryRow(ctx, `SELECT title FROM marketlens_import.character_armory_titles WHERE source_game=$1 AND region=$2 AND character_id=$3`, key...).Scan(&title); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	c.Title = nz(title)
	return c, nil
}

// TalentTexts returns shared talent descriptions by spell id (armory_talent_text).
func (s *Store) TalentTexts(ctx context.Context, ids []int) (map[int]string, error) {
	out := map[int]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `SELECT spell_id, coalesce(description,'') FROM marketlens_import.armory_talent_text WHERE spell_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var d string
		if err := rows.Scan(&id, &d); err != nil {
			return nil, err
		}
		out[id] = d
	}
	return out, rows.Err()
}

// ArmoryPageID finds the Armory page id of a census character, or "" when it has none.
// Forever matches region and full name; other editions match realm, region and name, and skip ambiguous names.
func (s *Store) ArmoryPageID(ctx context.Context, source, region, realm, name string) (string, error) {
	var ids []string
	var rows pgx.Rows
	var err error
	if source == "forever" {
		rows, err = s.db.Query(ctx, `SELECT public_id FROM marketlens_import.forever_armory_profiles
			WHERE region=$1 AND public_id IS NOT NULL AND lower(full_name)=lower($2) ORDER BY fetched_at DESC LIMIT 1`, region, name)
	} else {
		rows, err = s.db.Query(ctx, `SELECT DISTINCT public_id::text FROM marketlens_import.character_armory_profiles
			WHERE source_game=$1 AND lower(realm_name)=lower($2) AND ($3 = '' OR region=$3) AND lower(name)=lower($4) LIMIT 2`,
			source, realm, region, name)
	}
	if err != nil {
		return "", err
	}
	if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(ids) != 1 {
		return "", err
	}
	return ids[0], nil
}
