-- 4000_dungeon_consumers: feed consumers and incremental state for combat logs,
-- dungeon runs and the WoW: Forever Dungeon Journal catalog.
--
-- Writes the existing marketlens_import derived tables in the exact shape read
-- by internal/store/dungeons.go and combatlog.go, using typed wc.* helper and
-- applied-state tables so every feed item applies O(touched) deltas with no
-- full-table rebuilds.

-- Derived marketlens_import tables (idempotent for fresh test databases;
-- already present on staging and live snapshots).
CREATE TABLE IF NOT EXISTS marketlens_import.combatlog_npc_names (
    file_key    text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
    source_game text NOT NULL,
    npc_id      integer NOT NULL,
    name        text NOT NULL,
    deaths      integer NOT NULL,
    first_seen  timestamptz NOT NULL,
    last_seen   timestamptz NOT NULL,
    PRIMARY KEY (file_key, npc_id)
);

CREATE TABLE IF NOT EXISTS marketlens_import.combatlog_npc_levels (
    file_key    text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
    source_game text NOT NULL,
    npc_id      integer NOT NULL,
    level       smallint NOT NULL,
    sightings   integer NOT NULL,
    min_hp      integer NOT NULL,
    max_hp      integer NOT NULL,
    armor       integer,
    PRIMARY KEY (file_key, npc_id, level)
);

CREATE TABLE IF NOT EXISTS marketlens_import.combatlog_npc_abilities (
    file_key    text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
    source_game text NOT NULL,
    npc_id      integer NOT NULL,
    spell_id    integer NOT NULL,
    ability     text NOT NULL,
    school      integer,
    casts       integer NOT NULL,
    hits        integer NOT NULL,
    crits       integer NOT NULL,
    misses      integer NOT NULL,
    min_dmg     integer,
    max_dmg     integer,
    total_dmg   bigint NOT NULL,
    PRIMARY KEY (file_key, npc_id, spell_id)
);

CREATE TABLE IF NOT EXISTS marketlens_import.combatlog_npc_places (
    file_key    text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
    source_game text NOT NULL,
    npc_id      integer NOT NULL,
    ui_map_id   integer NOT NULL,
    map_name    text,
    sightings   integer NOT NULL,
    PRIMARY KEY (file_key, npc_id, ui_map_id)
);

CREATE TABLE IF NOT EXISTS marketlens_import.combatlog_npc_instances (
    file_key    text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
    source_game text NOT NULL,
    npc_id      integer NOT NULL,
    instance_id integer NOT NULL,
    sightings   integer NOT NULL,
    PRIMARY KEY (file_key, npc_id, instance_id)
);

CREATE TABLE IF NOT EXISTS marketlens_import.combatlog_npc_mechanics (
    file_key         text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
    source_game      text NOT NULL,
    npc_id           integer NOT NULL,
    spell_id         integer NOT NULL,
    ability          text NOT NULL,
    starts           integer NOT NULL,
    interrupted      integer NOT NULL,
    summons          integer NOT NULL,
    summon_name      text,
    gap_sum_ms       bigint NOT NULL,
    gap_n            integer NOT NULL,
    debuffs          integer NOT NULL,
    debuff_max_stack integer NOT NULL,
    debuff_ms_sum    bigint NOT NULL,
    debuff_n         integer NOT NULL,
    debuff_max_ms    bigint NOT NULL,
    volleys          integer NOT NULL,
    volley_hits      integer NOT NULL,
    PRIMARY KEY (file_key, npc_id, spell_id)
);

CREATE TABLE IF NOT EXISTS marketlens_import.combatlog_class_spells (
    file_key    text NOT NULL,
    source_game text NOT NULL,
    class_file  text NOT NULL,
    level       smallint NOT NULL,
    mode        text NOT NULL,
    spell_id    integer NOT NULL,
    name        text NOT NULL,
    periodic    boolean NOT NULL,
    events      integer NOT NULL,
    amount      bigint NOT NULL,
    crits       integer NOT NULL,
    low         integer NOT NULL,
    high        integer NOT NULL,
    overheal    bigint NOT NULL,
    PRIMARY KEY (file_key, source_game, class_file, level, mode, spell_id, name, periodic)
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_journal (
    id             smallint PRIMARY KEY CHECK (id = 1),
    addon          text NOT NULL,
    author         text NOT NULL,
    version        text,
    uploaders      integer NOT NULL,
    content_sha256 text NOT NULL,
    built_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeons (
    slug            text PRIMARY KEY,
    name            text NOT NULL UNIQUE,
    sort_order      integer NOT NULL,
    level_range     text,
    location        text,
    description     text,
    icon            text,
    is_new          boolean NOT NULL,
    loot_incomplete boolean NOT NULL
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_bosses (
    dungeon_slug text NOT NULL REFERENCES marketlens_import.forever_dungeons(slug) ON DELETE CASCADE,
    boss_order   integer NOT NULL,
    npc_id       integer,
    name         text NOT NULL,
    level        text,
    rare         boolean NOT NULL,
    description  text,
    killed_by    integer NOT NULL,
    PRIMARY KEY (dungeon_slug, boss_order)
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_boss_loot (
    dungeon_slug text NOT NULL,
    boss_order   integer NOT NULL,
    loot_order   integer NOT NULL,
    item_id      integer NOT NULL,
    item_name    text,
    slot         text,
    quality      smallint,
    drop_from    text,
    PRIMARY KEY (dungeon_slug, boss_order, loot_order),
    FOREIGN KEY (dungeon_slug, boss_order) REFERENCES marketlens_import.forever_dungeon_bosses ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_trash_loot (
    dungeon_slug text NOT NULL REFERENCES marketlens_import.forever_dungeons(slug) ON DELETE CASCADE,
    loot_order   integer NOT NULL,
    item_id      integer NOT NULL,
    item_name    text,
    slot         text,
    quality      smallint,
    drop_from    text,
    PRIMARY KEY (dungeon_slug, loot_order)
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_quests (
    dungeon_slug   text NOT NULL REFERENCES marketlens_import.forever_dungeons(slug) ON DELETE CASCADE,
    quest_order    integer NOT NULL,
    quest_id       integer,
    name           text NOT NULL,
    objective      text,
    pickup         text,
    turnin         text,
    faction        text,
    requires_level integer,
    reward_choice  boolean NOT NULL,
    PRIMARY KEY (dungeon_slug, quest_order)
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_quest_rewards (
    dungeon_slug text NOT NULL,
    quest_order  integer NOT NULL,
    reward_order integer NOT NULL,
    item_id      integer NOT NULL,
    item_name    text,
    quality      smallint,
    PRIMARY KEY (dungeon_slug, quest_order, reward_order),
    FOREIGN KEY (dungeon_slug, quest_order) REFERENCES marketlens_import.forever_dungeon_quests ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_quest_bosses (
    dungeon_slug text NOT NULL,
    quest_order  integer NOT NULL,
    boss_order   integer NOT NULL,
    boss_name    text NOT NULL,
    PRIMARY KEY (dungeon_slug, quest_order, boss_order),
    FOREIGN KEY (dungeon_slug, quest_order) REFERENCES marketlens_import.forever_dungeon_quests ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_guides (
    dungeon_slug text PRIMARY KEY,
    source_url   text NOT NULL,
    card_art     text,
    detail_art   text
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_guide_paragraphs (
    dungeon_slug text NOT NULL,
    para_order   integer NOT NULL,
    body         text NOT NULL,
    PRIMARY KEY (dungeon_slug, para_order)
);

CREATE TABLE IF NOT EXISTS marketlens_import.forever_dungeon_boss_portraits (
    dungeon_slug text NOT NULL,
    boss_name    text NOT NULL,
    portrait     text NOT NULL,
    PRIMARY KEY (dungeon_slug, boss_name)
);

-- Standard reader indexes plus targeted delta indexes for O(touched) updates.
CREATE INDEX IF NOT EXISTS combatlog_npc_names_npc ON marketlens_import.combatlog_npc_names (source_game, npc_id);
CREATE INDEX IF NOT EXISTS combatlog_npc_levels_npc ON marketlens_import.combatlog_npc_levels (source_game, npc_id);
CREATE INDEX IF NOT EXISTS combatlog_npc_abilities_npc ON marketlens_import.combatlog_npc_abilities (source_game, npc_id);
CREATE INDEX IF NOT EXISTS combatlog_npc_places_npc ON marketlens_import.combatlog_npc_places (source_game, npc_id);
CREATE INDEX IF NOT EXISTS combatlog_npc_places_map ON marketlens_import.combatlog_npc_places (source_game, ui_map_id);
CREATE INDEX IF NOT EXISTS combatlog_npc_instances_npc ON marketlens_import.combatlog_npc_instances (source_game, npc_id);
CREATE INDEX IF NOT EXISTS combatlog_npc_instances_inst ON marketlens_import.combatlog_npc_instances (source_game, instance_id);
CREATE INDEX IF NOT EXISTS combatlog_npc_mechanics_npc ON marketlens_import.combatlog_npc_mechanics (source_game, npc_id);
CREATE INDEX IF NOT EXISTS combatlog_class_spells_game ON marketlens_import.combatlog_class_spells (source_game, class_file, mode);
CREATE INDEX IF NOT EXISTS combatlog_class_spells_spell ON marketlens_import.combatlog_class_spells (source_game, spell_id);
CREATE INDEX IF NOT EXISTS forever_dungeon_boss_loot_item ON marketlens_import.forever_dungeon_boss_loot (item_id);
CREATE INDEX IF NOT EXISTS forever_dungeon_trash_loot_item ON marketlens_import.forever_dungeon_trash_loot (item_id);
CREATE INDEX IF NOT EXISTS forever_dungeon_bosses_npc ON marketlens_import.forever_dungeon_bosses (npc_id) WHERE npc_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS dungeon_run_kills_boss ON marketlens_import.dungeon_run_kills (source_game, dungeon, boss);
CREATE INDEX IF NOT EXISTS dungeon_run_kills_run ON marketlens_import.dungeon_run_kills (run_key) WHERE run_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS dungeon_run_loot_item ON marketlens_import.dungeon_run_loot (source_game, item_id);
CREATE INDEX IF NOT EXISTS dungeon_runs_dungeon ON marketlens_import.dungeon_runs (source_game, dungeon);

-- ---------------------------------------------------------------------------
-- Applied-state and delta-tracking tables in wc (typed columns only).
-- ---------------------------------------------------------------------------

-- Tracks the generation of each combat log file last applied by dungeon_combatlog.
CREATE TABLE IF NOT EXISTS wc.combatlog_applied (
    file_key       text PRIMARY KEY,
    source_game    text NOT NULL,
    content_sha256 text NOT NULL,
    applied_at     timestamptz NOT NULL DEFAULT now()
);

-- Per-file boss sightings per Forever instance, enabling exact subtraction
-- when a combat log is re-uploaded, replaced, or deleted.
CREATE TABLE IF NOT EXISTS wc.combatlog_file_boss_contrib (
    file_key     text NOT NULL,
    instance_id  integer NOT NULL,
    dungeon_slug text NOT NULL,
    sightings    bigint NOT NULL,
    PRIMARY KEY (file_key, instance_id, dungeon_slug)
);
CREATE INDEX IF NOT EXISTS combatlog_file_boss_contrib_inst
    ON wc.combatlog_file_boss_contrib (instance_id, dungeon_slug);

-- Aggregated Forever boss sightings per (instance_id, dungeon_slug), used as
-- rank-1 fallback for naming combatlog_npc_places (ui_map_id = -instance_id).
CREATE TABLE IF NOT EXISTS wc.combatlog_instance_boss_sightings (
    instance_id  integer NOT NULL,
    dungeon_slug text NOT NULL,
    sightings    bigint NOT NULL,
    PRIMARY KEY (instance_id, dungeon_slug)
);

-- Aggregated dungeon_run_kills counts per (instance_id, dungeon), used as
-- rank-0 authority for naming combatlog_npc_places (ui_map_id = -instance_id).
CREATE TABLE IF NOT EXISTS wc.combatlog_instance_run_map (
    instance_id integer NOT NULL,
    dungeon     text NOT NULL,
    kill_count  bigint NOT NULL,
    PRIMARY KEY (instance_id, dungeon)
);

-- Current resolved Forever dungeon name per instance_id > 1.
CREATE TABLE IF NOT EXISTS wc.combatlog_instance_name (
    instance_id integer PRIMARY KEY,
    map_name    text NOT NULL
);

-- Per-file spell -> class attribution evidence, so wc.combatlog_known_spell
-- stays exact on re-upload or deletion without scanning combatlog_class_spells.
CREATE TABLE IF NOT EXISTS wc.combatlog_file_spell_classes (
    file_key    text NOT NULL,
    source_game text NOT NULL,
    spell_id    integer NOT NULL,
    class_file  text NOT NULL,
    PRIMARY KEY (file_key, source_game, spell_id, class_file)
);

CREATE TABLE IF NOT EXISTS wc.combatlog_known_spell (
    source_game text NOT NULL,
    spell_id    integer NOT NULL,
    class_file  text NOT NULL,
    file_count  integer NOT NULL,
    PRIMARY KEY (source_game, spell_id, class_file)
);

-- Applied state for dungeon_run consumer: run metadata, per-boss kill times
-- (for O(window) cross-uploader grouping), and map_id contributions.
CREATE TABLE IF NOT EXISTS wc.dungeon_run_applied (
    run_key     text PRIMARY KEY,
    source_game text NOT NULL,
    dungeon     text NOT NULL,
    group_key   text NOT NULL,
    applied_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS dungeon_run_applied_group
    ON wc.dungeon_run_applied (source_game, dungeon, group_key);

CREATE TABLE IF NOT EXISTS wc.dungeon_run_boss_time (
    run_key     text NOT NULL,
    source_game text NOT NULL,
    dungeon     text NOT NULL,
    boss        text NOT NULL,
    killed_at   bigint NOT NULL,
    PRIMARY KEY (run_key, boss)
);
CREATE INDEX IF NOT EXISTS dungeon_run_boss_time_win
    ON wc.dungeon_run_boss_time (source_game, dungeon, boss, killed_at);

CREATE TABLE IF NOT EXISTS wc.dungeon_run_map_contrib (
    run_key     text NOT NULL,
    instance_id integer NOT NULL,
    dungeon     text NOT NULL,
    kill_count  integer NOT NULL,
    PRIMARY KEY (run_key, instance_id, dungeon)
);

-- Applied state for dungeon_catalog consumer: per-character player journal
-- kill tracking (scope = 'journal:...') and static catalog/guide captures.
CREATE TABLE IF NOT EXISTS wc.dungeon_journal_scope (
    scope          text PRIMARY KEY,
    content_sha256 text NOT NULL,
    has_kills      boolean NOT NULL DEFAULT false,
    applied_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS wc.dungeon_journal_scope_kills (
    scope        text NOT NULL REFERENCES wc.dungeon_journal_scope(scope) ON DELETE CASCADE,
    dungeon_name text NOT NULL,
    boss_key     text NOT NULL,
    PRIMARY KEY (scope, dungeon_name, boss_key)
);

CREATE TABLE IF NOT EXISTS wc.dungeon_journal_boss_counts (
    dungeon_name text NOT NULL,
    boss_key     text NOT NULL,
    kill_count   integer NOT NULL,
    PRIMARY KEY (dungeon_name, boss_key)
);

CREATE TABLE IF NOT EXISTS wc.dungeon_catalog_applied (
    scope          text PRIMARY KEY,
    format         text NOT NULL,
    content_sha256 text NOT NULL,
    applied_at     timestamptz NOT NULL DEFAULT now()
);

-- ---------------------------------------------------------------------------
-- Privileges for wc_web (read-only) and wc_worker / wc_maint (writers).
-- ---------------------------------------------------------------------------
GRANT SELECT ON
    marketlens_import.combatlog_npc_names,
    marketlens_import.combatlog_npc_levels,
    marketlens_import.combatlog_npc_abilities,
    marketlens_import.combatlog_npc_places,
    marketlens_import.combatlog_npc_instances,
    marketlens_import.combatlog_npc_mechanics,
    marketlens_import.combatlog_class_spells,
    marketlens_import.forever_dungeon_journal,
    marketlens_import.forever_dungeons,
    marketlens_import.forever_dungeon_bosses,
    marketlens_import.forever_dungeon_boss_loot,
    marketlens_import.forever_dungeon_trash_loot,
    marketlens_import.forever_dungeon_quests,
    marketlens_import.forever_dungeon_quest_rewards,
    marketlens_import.forever_dungeon_quest_bosses,
    marketlens_import.forever_dungeon_guides,
    marketlens_import.forever_dungeon_guide_paragraphs,
    marketlens_import.forever_dungeon_boss_portraits
    TO wc_web, wc_worker, wc_maint;

GRANT INSERT, UPDATE, DELETE ON
    marketlens_import.combatlog_npc_names,
    marketlens_import.combatlog_npc_levels,
    marketlens_import.combatlog_npc_abilities,
    marketlens_import.combatlog_npc_places,
    marketlens_import.combatlog_npc_instances,
    marketlens_import.combatlog_npc_mechanics,
    marketlens_import.combatlog_class_spells,
    marketlens_import.forever_dungeon_journal,
    marketlens_import.forever_dungeons,
    marketlens_import.forever_dungeon_bosses,
    marketlens_import.forever_dungeon_boss_loot,
    marketlens_import.forever_dungeon_trash_loot,
    marketlens_import.forever_dungeon_quests,
    marketlens_import.forever_dungeon_quest_rewards,
    marketlens_import.forever_dungeon_quest_bosses,
    marketlens_import.forever_dungeon_guides,
    marketlens_import.forever_dungeon_guide_paragraphs,
    marketlens_import.forever_dungeon_boss_portraits
    TO wc_worker, wc_maint;

-- dungeon_run consumer maintains cross-uploader group_key on dungeon_runs.
GRANT UPDATE (group_key) ON marketlens_import.dungeon_runs TO wc_worker, wc_maint;

GRANT SELECT ON
    wc.combatlog_applied,
    wc.combatlog_file_boss_contrib,
    wc.combatlog_instance_boss_sightings,
    wc.combatlog_instance_run_map,
    wc.combatlog_instance_name,
    wc.combatlog_file_spell_classes,
    wc.combatlog_known_spell,
    wc.dungeon_run_applied,
    wc.dungeon_run_boss_time,
    wc.dungeon_run_map_contrib,
    wc.dungeon_journal_scope,
    wc.dungeon_journal_scope_kills,
    wc.dungeon_journal_boss_counts,
    wc.dungeon_catalog_applied
    TO wc_web, wc_worker, wc_maint;

GRANT INSERT, UPDATE, DELETE ON
    wc.combatlog_applied,
    wc.combatlog_file_boss_contrib,
    wc.combatlog_instance_boss_sightings,
    wc.combatlog_instance_run_map,
    wc.combatlog_instance_name,
    wc.combatlog_file_spell_classes,
    wc.combatlog_known_spell,
    wc.dungeon_run_applied,
    wc.dungeon_run_boss_time,
    wc.dungeon_run_map_contrib,
    wc.dungeon_journal_scope,
    wc.dungeon_journal_scope_kills,
    wc.dungeon_journal_boss_counts,
    wc.dungeon_catalog_applied
    TO wc_worker, wc_maint;

-- Feed consumers (owner 'grok' satisfies wc.feed_consumer_owner_check).
INSERT INTO wc.feed_consumer (name, owner, kinds, enabled) VALUES
    ('dungeon_combatlog', 'grok', '{combatlog}', true),
    ('dungeon_run', 'grok', '{dungeon_run}', true),
    ('dungeon_catalog', 'grok', '{dungeon_catalog}', true)
ON CONFLICT (name) DO NOTHING;
