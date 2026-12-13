-- Canonical item-name dictionary per edition and locale, kept current while
-- auction snapshots are written, so the importer and the site stop scanning
-- local_auction_snapshots for names. Precedence: the newest observation wins
-- (captured_at); a placeholder or empty name never replaces a real one. Every
-- current writer requests or assumes en_US names; no source records a locale.
CREATE TABLE marketlens_import.auction_item_names (
 source_game text NOT NULL,
 locale text NOT NULL DEFAULT 'en_US',
 item_id bigint NOT NULL,
 name text NOT NULL,
 crafter text,
 item_source text,
 observed_at bigint NOT NULL,
 PRIMARY KEY(source_game,locale,item_id));
CREATE INDEX auction_item_names_name ON marketlens_import.auction_item_names(source_game,locale,name);

-- Resumable backfill position per edition (item_id high-water mark).
CREATE TABLE marketlens_import.auction_item_names_backfill (
 source_game text PRIMARY KEY,
 after_item bigint NOT NULL DEFAULT -1,
 done boolean NOT NULL DEFAULT false,
 updated_at timestamptz NOT NULL DEFAULT now());

-- One keyed upsert per observation. A repeat of the current name and crafter
-- only advances observed_at when it is at least 6 h newer, so a daily cycle
-- writes a few rows per item instead of one per house.
CREATE FUNCTION marketlens_import.auction_item_name_observe(p_source text,p_item bigint,p_name text,p_crafter text,p_item_source text,p_at bigint)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE cur record;
BEGIN
 IF p_name IS NULL OR p_name='' OR p_name ~ '^item:[0-9]+$' OR p_item IS NULL OR p_at IS NULL THEN
  RETURN;
 END IF;
 SELECT name,crafter,observed_at INTO cur FROM marketlens_import.auction_item_names
  WHERE source_game=p_source AND locale='en_US' AND item_id=p_item;
 IF NOT FOUND THEN
  INSERT INTO marketlens_import.auction_item_names(source_game,locale,item_id,name,crafter,item_source,observed_at)
  VALUES(p_source,'en_US',p_item,p_name,p_crafter,p_item_source,p_at)
  ON CONFLICT(source_game,locale,item_id) DO UPDATE SET name=excluded.name,crafter=excluded.crafter,item_source=excluded.item_source,observed_at=excluded.observed_at
  WHERE excluded.observed_at>auction_item_names.observed_at;
  RETURN;
 END IF;
 IF p_at<=cur.observed_at THEN
  RETURN;
 END IF;
 IF (cur.name,cur.crafter) IS NOT DISTINCT FROM (p_name,p_crafter) AND p_at<cur.observed_at+21600 THEN
  RETURN;
 END IF;
 UPDATE marketlens_import.auction_item_names SET name=p_name,crafter=p_crafter,item_source=p_item_source,observed_at=p_at
  WHERE source_game=p_source AND locale='en_US' AND item_id=p_item AND observed_at<p_at;
END $$;

CREATE FUNCTION marketlens_import.auction_item_name_capture() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM marketlens_import.auction_item_name_observe(NEW.source_game,NEW.item_id,NEW.name,NEW.crafter,NEW.item_source,NEW.captured_at);
 RETURN NULL;
END $$;
CREATE TRIGGER auction_item_name_capture AFTER INSERT ON marketlens_import.local_auction_snapshots
 FOR EACH ROW EXECUTE FUNCTION marketlens_import.auction_item_name_capture();

-- One bounded backfill page: the newest real name per item for item ids after
-- p_after, at most p_items ids. Returns the last item id covered, or NULL when
-- the edition is finished.
CREATE FUNCTION marketlens_import.auction_item_names_backfill_step(p_source text,p_items integer)
RETURNS bigint LANGUAGE plpgsql AS $$
DECLARE v_after bigint; v_last bigint; r record;
BEGIN
 INSERT INTO marketlens_import.auction_item_names_backfill(source_game) VALUES(p_source) ON CONFLICT DO NOTHING;
 SELECT after_item INTO v_after FROM marketlens_import.auction_item_names_backfill WHERE source_game=p_source AND NOT done FOR UPDATE;
 IF NOT FOUND THEN RETURN NULL; END IF;
 SELECT max(item_id) INTO v_last FROM (
  SELECT DISTINCT item_id FROM marketlens_import.local_auction_snapshots
  WHERE source_game=p_source AND item_id>v_after ORDER BY item_id LIMIT p_items) k;
 IF v_last IS NULL THEN
  UPDATE marketlens_import.auction_item_names_backfill SET done=true,updated_at=now() WHERE source_game=p_source;
  RETURN NULL;
 END IF;
 FOR r IN SELECT DISTINCT ON (item_id) item_id,name,crafter,item_source,captured_at
   FROM marketlens_import.local_auction_snapshots
   WHERE source_game=p_source AND item_id>v_after AND item_id<=v_last AND name<>'' AND name !~ '^item:[0-9]+$'
   ORDER BY item_id,captured_at DESC LOOP
  PERFORM marketlens_import.auction_item_name_observe(p_source,r.item_id,r.name,r.crafter,r.item_source,r.captured_at);
 END LOOP;
 UPDATE marketlens_import.auction_item_names_backfill SET after_item=v_last,updated_at=now() WHERE source_game=p_source;
 RETURN v_last;
END $$;

GRANT SELECT,INSERT,UPDATE ON marketlens_import.auction_item_names,marketlens_import.auction_item_names_backfill TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.auction_item_names TO wc_worker,wc_web;
GRANT EXECUTE ON FUNCTION marketlens_import.auction_item_name_observe(text,bigint,text,text,text,bigint),marketlens_import.auction_item_names_backfill_step(text,integer) TO wc_ingest,wc_maint;
