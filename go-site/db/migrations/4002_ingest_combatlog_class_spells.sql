-- 4002_ingest_combatlog_class_spells: per-generation player class/spell facts
-- written by combatlog.Prepare and consumed incrementally by dungeon_combatlog.

CREATE TABLE IF NOT EXISTS marketlens_import.ingest_combatlog_class_spells (
    file_key       text NOT NULL REFERENCES marketlens_import.combatlog_files(file_key) ON DELETE CASCADE,
    source_game    text NOT NULL,
    content_sha256 text NOT NULL,
    class_file     text NOT NULL,
    level          smallint NOT NULL,
    mode           text NOT NULL,
    spell_id       integer NOT NULL,
    name           text NOT NULL,
    periodic       boolean NOT NULL,
    events         integer NOT NULL,
    amount         bigint NOT NULL,
    crits          integer NOT NULL,
    low            integer NOT NULL,
    high           integer NOT NULL,
    overheal       bigint NOT NULL,
    PRIMARY KEY (file_key, content_sha256, class_file, level, mode, spell_id, name, periodic)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON marketlens_import.ingest_combatlog_class_spells TO wc_ingest, wc_maint;
GRANT SELECT ON marketlens_import.ingest_combatlog_class_spells TO wc_worker;
