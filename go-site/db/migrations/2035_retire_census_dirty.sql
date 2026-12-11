-- Only retire the unused PHP dirty writer when the durable Go replacement exists.
-- Keep the historical queue and functions for rollback; do not remove other triggers.
DO $retire$
DECLARE t record; replacement text;
BEGIN
 FOR t IN SELECT g.oid,g.tgname,g.tgrelid,n.nspname,c.relname
   FROM pg_trigger g JOIN pg_class c ON c.oid=g.tgrelid
   JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname='marketlens_import' AND g.tgname LIKE 'census_dirty_%'
     AND NOT g.tgisinternal
 LOOP
   replacement := replace(t.tgname,'census_dirty_','wc_feed_');
   IF NOT EXISTS (SELECT FROM pg_trigger g WHERE g.tgrelid=t.tgrelid
      AND g.tgname=replacement AND g.tgenabled IN ('O','A')) THEN
     RAISE EXCEPTION 'refusing to retire %.%: enabled % replacement missing',t.relname,t.tgname,replacement;
   END IF;
   EXECUTE format('DROP TRIGGER %I ON %I.%I',t.tgname,t.nspname,t.relname);
 END LOOP;
END $retire$;
