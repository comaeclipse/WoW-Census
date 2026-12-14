-- Dataset joins use only (source_game, game). Ingestion also updates
-- timestamps on existing datasets. Keep real membership changes blocking.
DO $change$
DECLARE orig text; f text;
BEGIN
 orig:=pg_get_functiondef('wc.rolling_indirect()'::regprocedure);
 f:=replace(orig,' IF TG_OP=''TRUNCATE'' OR TG_TABLE_NAME=''collection_alias'' THEN',$patch$
 IF TG_TABLE_NAME='datasets' AND TG_OP='UPDATE' THEN
  INSERT INTO wc.rolling_gap(edition,source)
   SELECT DISTINCT coalesce(source_game,'*'),TG_TABLE_NAME FROM (
    (SELECT source_game,game FROM prior_rows EXCEPT ALL SELECT source_game,game FROM next_rows)
    UNION ALL
    (SELECT source_game,game FROM next_rows EXCEPT ALL SELECT source_game,game FROM prior_rows)
   ) diff ON CONFLICT DO NOTHING;
  RETURN NULL;
 END IF;
 IF TG_OP='TRUNCATE' OR TG_TABLE_NAME='collection_alias' THEN$patch$);
 IF orig=f THEN RAISE EXCEPTION 'indirect trigger drift'; END IF;
 EXECUTE f;
END $change$;
