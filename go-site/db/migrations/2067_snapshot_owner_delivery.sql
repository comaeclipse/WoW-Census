-- A snapshot can arrive before its profile binding commits. Carry that
-- exact natural key through the existing transactional feed. Profile changes
-- already queue both old and new owners, even after a key was acknowledged.
DO $change$
DECLARE orig text; f text;
BEGIN
 orig:=pg_get_functiondef('wc.rolling_capture()'::regprocedure);
 f:=replace(orig,' changes:=concat_ws(', $patch$
 IF TG_TABLE_NAME='character_armory_snapshots' THEN
  projection:=replace(projection,'p.identity_id id','p.identity_id id,x.character_id::text || '':'' || x.region AS profile_key');
  changes:=concat_ws(' UNION ALL ',
   CASE WHEN TG_OP<>'INSERT' THEN format(projection,'rolling_old') END,
   CASE WHEN TG_OP<>'DELETE' THEN format(projection,'rolling_new') END);
  EXECUTE 'INSERT INTO wc.feed_pending AS f(consumer,kind,edition,key)
    SELECT DISTINCT ''rolling_activity'',
      CASE WHEN id IS NULL THEN ''rolling_snapshot'' ELSE ''rolling_identity'' END,
      edition,coalesce(id::text,profile_key) FROM ('||changes||') k
    ORDER BY 2,3,4 ON CONFLICT(consumer,kind,edition,key)
    DO UPDATE SET version=f.version+1,changed_at=now()';
  RETURN NULL;
 END IF;
 changes:=concat_ws($patch$);
 IF orig=f OR strpos(orig,'p.identity_id id FROM %s x')=0 THEN RAISE EXCEPTION 'rolling capture drift';END IF;
 EXECUTE f;
END $change$;
