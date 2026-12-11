CREATE TABLE IF NOT EXISTS marketlens_import.dungeon_run_kills (
        kill_key text PRIMARY KEY, source_game text NOT NULL, dungeon text NOT NULL, boss text NOT NULL,
        npc_name text, killed_at bigint NOT NULL, map_id integer);
CREATE TABLE IF NOT EXISTS marketlens_import.dungeon_run_loot (
        kill_key text NOT NULL REFERENCES marketlens_import.dungeon_run_kills(kill_key) ON DELETE CASCADE,
        source_game text NOT NULL, item_id integer NOT NULL, item_name text, quality smallint,
        quantity integer NOT NULL, PRIMARY KEY (kill_key, item_id));
CREATE TABLE IF NOT EXISTS marketlens_import.dungeon_runs (
        run_key text PRIMARY KEY, source_game text NOT NULL, dungeon text NOT NULL, map_id integer,
        started_at bigint NOT NULL, final_kill bigint, last_seen bigint, completed boolean NOT NULL,
        deaths integer NOT NULL, releases integer NOT NULL, boss_kills integer NOT NULL, trash_kills integer NOT NULL,
        money integer, group_key text NOT NULL);
ALTER TABLE marketlens_import.dungeon_run_kills ADD COLUMN IF NOT EXISTS run_key text;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.dungeon_runs TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.dungeon_runs TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.dungeon_run_kills TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.dungeon_run_kills TO wc_worker;
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.dungeon_run_loot TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.dungeon_run_loot TO wc_worker;
