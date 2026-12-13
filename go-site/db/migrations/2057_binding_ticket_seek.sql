-- TG_TABLE_NAME is name. Use the text equality operator for the existing
-- (src,k) primary key. Preserve the 2049 ticket lifecycle and lock order.
DO $$ BEGIN
 IF (SELECT md5(replace(prosrc,chr(13),'')) FROM pg_proc
     WHERE oid='wc.binding_changed()'::regprocedure)
    IS DISTINCT FROM '524dca3bad912070036fc35d8cee63b0' THEN
   RAISE EXCEPTION 'review binding_changed drift';
 END IF;
END $$;
CREATE OR REPLACE FUNCTION wc.binding_changed() RETURNS trigger LANGUAGE plpgsql
 SECURITY DEFINER SET search_path=pg_catalog,wc AS $$
DECLARE k text[]; ed text;
BEGIN
 IF TG_OP<>'DELETE' THEN k:=wc.binding_key(TG_TABLE_NAME,NEW); END IF;
 IF TG_OP<>'INSERT' AND OLD.identity_id IS NULL THEN
  IF TG_OP='DELETE' OR NEW.identity_id IS NOT NULL OR wc.binding_key(TG_TABLE_NAME,OLD)<>k THEN
   DELETE FROM wc.binding_review q WHERE q.src=TG_TABLE_NAME::text AND q.k=wc.binding_key(TG_TABLE_NAME,OLD);
  END IF;
 END IF;
 IF TG_OP<>'DELETE' AND NEW.identity_id IS NULL THEN
  ed:=CASE WHEN TG_TABLE_NAME IN ('character_inspects','character_armory_profiles') THEN k[1] ELSE 'forever' END;
  INSERT INTO wc.binding_review AS q(src,k,edition,reason) VALUES(TG_TABLE_NAME,k,ed,'pending')
   ON CONFLICT ON CONSTRAINT binding_review_pkey DO UPDATE SET reason='pending',queued_at=excluded.queued_at WHERE q.reason<>'pending';
 END IF;
 RETURN NULL;
END $$;
