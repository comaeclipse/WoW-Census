-- 1002_identity: stable character and guild ids (owner: Claude).
-- API: internal/worker/identity; rules: docs/go-native/COORDINATION.md.
--
-- Natural keys follow the legacy character_key rules (tools/import-functions.py):
--   realm key = realm lowercased with everything but a-z0-9 removed ("Ra-den" = "raden")
--   name key  = name lowercased and trimmed (accents kept: "Dárk Night" = "dárk night")
--   WoW: Forever has no stable realms: realm key is '' (name + region is the identity).
-- Blizzard character ids bind an identity across renames and transfers, except
-- in WoW: Forever, where they are not unique per region and are ignored.
-- Resolve never merges; wc.merge_characters (Claude's reconciler) does.

CREATE OR REPLACE FUNCTION wc.realm_key(text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT regexp_replace(lower(coalesce($1, '')), '[^a-z0-9]+', '', 'g')
$$;

CREATE OR REPLACE FUNCTION wc.name_key(text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT lower(btrim(coalesce($1, '')))
$$;

CREATE TABLE wc.character_identity (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    edition     text NOT NULL,
    region      text NOT NULL,
    armory_id   bigint,
    merged_into bigint REFERENCES wc.character_identity(id),
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX character_identity_armory ON wc.character_identity (edition, region, armory_id) WHERE armory_id IS NOT NULL;

-- Name keys point at the identity that currently holds the name. Data seen
-- under a name before it moved stays with the identity it was resolved to.
CREATE TABLE wc.character_name (
    edition    text NOT NULL,
    region     text NOT NULL,
    realm_key  text NOT NULL,
    name_key   text NOT NULL,
    id         bigint NOT NULL REFERENCES wc.character_identity(id),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (edition, region, realm_key, name_key)
);
CREATE INDEX character_name_id ON wc.character_name (id);

CREATE TABLE wc.guild_identity (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    edition     text NOT NULL,
    region      text NOT NULL,
    merged_into bigint REFERENCES wc.guild_identity(id),
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- scope_key: realm key + faction, or for WoW: Forever 'ruleset:<ruleset>' + faction.
CREATE TABLE wc.guild_name (
    edition    text NOT NULL,
    region     text NOT NULL,
    scope_key  text NOT NULL,
    name_key   text NOT NULL,
    id         bigint NOT NULL REFERENCES wc.guild_identity(id),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (edition, region, scope_key, name_key)
);
CREATE INDEX guild_name_id ON wc.guild_name (id);

-- Audit trail: name moves, possible duplicates, merges.
CREATE TABLE wc.identity_event (
    at     timestamptz NOT NULL DEFAULT now(),
    entity text NOT NULL CHECK (entity IN ('character', 'guild')),
    id     bigint NOT NULL,
    other  bigint,
    kind   text NOT NULL CHECK (kind IN ('name_moved', 'possible_duplicate', 'merged')),
    detail text
);
CREATE INDEX identity_event_id ON wc.identity_event (entity, id);

CREATE OR REPLACE FUNCTION wc.character_survivor(p_id bigint) RETURNS bigint
LANGUAGE plpgsql STABLE AS $$
DECLARE cur bigint := p_id; nxt bigint; hops int := 0;
BEGIN
    LOOP
        SELECT merged_into INTO nxt FROM wc.character_identity WHERE id = cur;
        EXIT WHEN nxt IS NULL;
        cur := nxt; hops := hops + 1;
        IF hops > 100 THEN RAISE EXCEPTION 'identity: merge cycle at %', p_id; END IF;
    END LOOP;
    RETURN cur;
END $$;

CREATE OR REPLACE FUNCTION wc.guild_survivor(p_id bigint) RETURNS bigint
LANGUAGE plpgsql STABLE AS $$
DECLARE cur bigint := p_id; nxt bigint; hops int := 0;
BEGIN
    LOOP
        SELECT merged_into INTO nxt FROM wc.guild_identity WHERE id = cur;
        EXIT WHEN nxt IS NULL;
        cur := nxt; hops := hops + 1;
        IF hops > 100 THEN RAISE EXCEPTION 'identity: guild merge cycle at %', p_id; END IF;
    END LOOP;
    RETURN cur;
END $$;

-- Resolve a batch of characters to ids, in input order. Natural keys are
-- locked (transaction advisory locks) in one global order first, so concurrent
-- batches never deadlock and never create two ids for one key.
CREATE OR REPLACE FUNCTION wc.resolve_characters(p_edition text[], p_region text[], p_realm text[], p_name text[], p_armory bigint[])
RETURNS bigint[]
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    n int := coalesce(array_length(p_name, 1), 0);
    out bigint[] := '{}';
    i int; ed text; rg text; rk text; nk text; arm bigint;
    by_name bigint; by_arm bigint; name_arm bigint; cur bigint; prev bigint;
BEGIN
    IF array_length(p_edition, 1) IS DISTINCT FROM array_length(p_name, 1)
       OR array_length(p_region, 1) IS DISTINCT FROM array_length(p_name, 1)
       OR array_length(p_realm, 1) IS DISTINCT FROM array_length(p_name, 1)
       OR array_length(p_armory, 1) IS DISTINCT FROM array_length(p_name, 1) THEN
        RAISE EXCEPTION 'identity: input arrays differ in length';
    END IF;

    PERFORM pg_advisory_xact_lock(h) FROM (
        SELECT hashtextextended('wcid:c:n:' || p_edition[j] || '|' || coalesce(p_region[j], '') || '|'
               || CASE WHEN p_edition[j] = 'forever' THEN '' ELSE realm_key(p_realm[j]) END || '|' || name_key(p_name[j]), 0) AS h
          FROM generate_subscripts(p_name, 1) j
        UNION
        SELECT hashtextextended('wcid:c:a:' || p_edition[j] || '|' || coalesce(p_region[j], '') || '|' || p_armory[j], 0)
          FROM generate_subscripts(p_name, 1) j
         WHERE p_armory[j] > 0 AND p_edition[j] <> 'forever'
    ) s ORDER BY h;

    FOR i IN 1..n LOOP
        ed := p_edition[i];
        rg := coalesce(p_region[i], '');
        nk := name_key(p_name[i]);
        rk := CASE WHEN ed = 'forever' THEN '' ELSE realm_key(p_realm[i]) END;
        arm := CASE WHEN ed <> 'forever' AND p_armory[i] > 0 THEN p_armory[i] END;
        IF ed IS NULL OR ed = '' OR nk = '' THEN
            RAISE EXCEPTION 'identity: character % has no edition or name', i;
        END IF;

        by_name := NULL; by_arm := NULL; name_arm := NULL; cur := NULL;
        SELECT c.id INTO by_name FROM character_name c
         WHERE c.edition = ed AND c.region = rg AND c.realm_key = rk AND c.name_key = nk;
        IF arm IS NOT NULL THEN
            SELECT c.id INTO by_arm FROM character_identity c
             WHERE c.edition = ed AND c.region = rg AND c.armory_id = arm;
        END IF;

        IF by_arm IS NOT NULL THEN
            cur := by_arm;
        ELSIF by_name IS NOT NULL THEN
            SELECT c.armory_id INTO name_arm FROM character_identity c WHERE c.id = character_survivor(by_name);
            IF arm IS NOT NULL AND name_arm IS NOT NULL AND name_arm <> arm THEN
                cur := NULL; -- the name now belongs to a different Blizzard character
            ELSE
                cur := by_name;
                IF arm IS NOT NULL AND name_arm IS NULL THEN
                    UPDATE character_identity SET armory_id = arm WHERE id = character_survivor(by_name);
                END IF;
            END IF;
        END IF;
        IF cur IS NULL THEN
            INSERT INTO character_identity (edition, region, armory_id) VALUES (ed, rg, arm) RETURNING id INTO cur;
        END IF;
        cur := character_survivor(cur);

        IF by_name IS NULL THEN
            INSERT INTO character_name (edition, region, realm_key, name_key, id) VALUES (ed, rg, rk, nk, cur);
        ELSE
            prev := character_survivor(by_name);
            IF prev <> cur THEN
                UPDATE character_name SET id = cur, updated_at = now()
                 WHERE edition = ed AND region = rg AND realm_key = rk AND name_key = nk;
                INSERT INTO identity_event (entity, id, other, kind, detail)
                VALUES ('character', prev, cur,
                        CASE WHEN name_arm IS NULL AND by_arm IS NOT NULL THEN 'possible_duplicate' ELSE 'name_moved' END,
                        ed || '|' || rg || '|' || rk || '|' || nk);
                PERFORM feed_emit('character', ed, ARRAY[prev::text]);
            END IF;
        END IF;
        out := out || cur;
    END LOOP;
    RETURN out;
END $$;

CREATE OR REPLACE FUNCTION wc.guild_scope_key(p_edition text, p_realm text, p_ruleset text, p_faction text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE WHEN p_edition = 'forever'
                THEN 'ruleset:' || lower(coalesce(p_ruleset, ''))
                ELSE wc.realm_key(p_realm) END
           || '|' || lower(coalesce(p_faction, ''))
$$;

CREATE OR REPLACE FUNCTION wc.resolve_guilds(p_edition text[], p_region text[], p_realm text[], p_name text[], p_ruleset text[], p_faction text[])
RETURNS bigint[]
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE
    n int := coalesce(array_length(p_name, 1), 0);
    out bigint[] := '{}';
    i int; ed text; rg text; sk text; nk text; cur bigint;
BEGIN
    IF array_length(p_edition, 1) IS DISTINCT FROM array_length(p_name, 1)
       OR array_length(p_region, 1) IS DISTINCT FROM array_length(p_name, 1)
       OR array_length(p_realm, 1) IS DISTINCT FROM array_length(p_name, 1)
       OR array_length(p_ruleset, 1) IS DISTINCT FROM array_length(p_name, 1)
       OR array_length(p_faction, 1) IS DISTINCT FROM array_length(p_name, 1) THEN
        RAISE EXCEPTION 'identity: input arrays differ in length';
    END IF;

    PERFORM pg_advisory_xact_lock(h) FROM (
        SELECT hashtextextended('wcid:g:' || p_edition[j] || '|' || coalesce(p_region[j], '') || '|'
               || guild_scope_key(p_edition[j], p_realm[j], p_ruleset[j], p_faction[j]) || '|' || name_key(p_name[j]), 0) AS h
          FROM generate_subscripts(p_name, 1) j
    ) s ORDER BY h;

    FOR i IN 1..n LOOP
        ed := p_edition[i];
        rg := coalesce(p_region[i], '');
        sk := guild_scope_key(ed, p_realm[i], p_ruleset[i], p_faction[i]);
        nk := name_key(p_name[i]);
        IF ed IS NULL OR ed = '' OR nk = '' THEN
            RAISE EXCEPTION 'identity: guild % has no edition or name', i;
        END IF;
        cur := NULL;
        SELECT g.id INTO cur FROM guild_name g
         WHERE g.edition = ed AND g.region = rg AND g.scope_key = sk AND g.name_key = nk;
        IF cur IS NULL THEN
            INSERT INTO guild_identity (edition, region) VALUES (ed, rg) RETURNING id INTO cur;
            INSERT INTO guild_name (edition, region, scope_key, name_key, id) VALUES (ed, rg, sk, nk, cur);
        END IF;
        out := out || guild_survivor(cur);
    END LOOP;
    RETURN out;
END $$;

-- Merge one character identity into another (reconciler only). Names move to
-- the survivor, the Blizzard id moves if the survivor has none, and both ids
-- are emitted so every consumer subtracts the loser and recounts the survivor.
CREATE OR REPLACE FUNCTION wc.merge_characters(p_loser bigint, p_survivor bigint, p_reason text)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, wc AS $$
DECLARE l record; s record; target bigint;
BEGIN
    target := character_survivor(p_survivor);
    PERFORM pg_advisory_xact_lock(hashtextextended('wcid:merge:c', 0));
    SELECT * INTO l FROM character_identity WHERE id = p_loser FOR UPDATE;
    SELECT * INTO s FROM character_identity WHERE id = target FOR UPDATE;
    IF l.id IS NULL OR s.id IS NULL THEN RAISE EXCEPTION 'identity: merge % into %: unknown id', p_loser, p_survivor; END IF;
    IF l.id = s.id THEN RETURN; END IF;
    IF l.merged_into IS NOT NULL THEN RAISE EXCEPTION 'identity: % is already merged', p_loser; END IF;
    IF (l.edition, l.region) IS DISTINCT FROM (s.edition, s.region) THEN
        RAISE EXCEPTION 'identity: cannot merge across editions or regions (% into %)', p_loser, target;
    END IF;
    IF l.armory_id IS NOT NULL AND s.armory_id IS NOT NULL AND l.armory_id <> s.armory_id THEN
        RAISE EXCEPTION 'identity: % and % have different Blizzard ids', p_loser, target;
    END IF;
    UPDATE character_identity SET merged_into = target, armory_id = NULL WHERE id = l.id;
    IF s.armory_id IS NULL AND l.armory_id IS NOT NULL THEN
        UPDATE character_identity SET armory_id = l.armory_id WHERE id = target;
    END IF;
    UPDATE character_name SET id = target, updated_at = now() WHERE id = l.id;
    INSERT INTO identity_event (entity, id, other, kind, detail) VALUES ('character', l.id, target, 'merged', p_reason);
    PERFORM feed_emit('character', l.edition, ARRAY[l.id::text, target::text]);
END $$;

REVOKE ALL ON FUNCTION wc.resolve_characters(text[], text[], text[], text[], bigint[]) FROM PUBLIC;
REVOKE ALL ON FUNCTION wc.resolve_guilds(text[], text[], text[], text[], text[], text[]) FROM PUBLIC;
REVOKE ALL ON FUNCTION wc.merge_characters(bigint, bigint, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION wc.resolve_characters(text[], text[], text[], text[], bigint[]) TO wc_ingest, wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.resolve_guilds(text[], text[], text[], text[], text[], text[]) TO wc_ingest, wc_worker, wc_maint;
GRANT EXECUTE ON FUNCTION wc.merge_characters(bigint, bigint, text) TO wc_worker, wc_maint;
-- Identity tables are readable by everyone, written only through the functions.
GRANT SELECT ON wc.character_identity, wc.character_name, wc.guild_identity, wc.guild_name, wc.identity_event
   TO wc_web, wc_ingest, wc_worker, wc_maint;
REVOKE INSERT, UPDATE, DELETE ON wc.character_identity, wc.character_name, wc.guild_identity, wc.guild_name, wc.identity_event
   FROM wc_worker, wc_maint;
