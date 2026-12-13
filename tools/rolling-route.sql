-- psql -v edition=... -v publish=true|false. Certificate must already exist.
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL lock_timeout='250ms';
SET LOCAL statement_timeout='3s';
SELECT set_config('wc.target_edition', :'edition', true),set_config('wc.publish', :'publish',true);
DO $$
DECLARE ed text:=current_setting('wc.target_edition'); onoff boolean:=current_setting('wc.publish')::boolean;
BEGIN
 PERFORM 1 FROM wc.rolling_release WHERE edition=ed FOR UPDATE;
 IF NOT FOUND THEN RAISE EXCEPTION 'missing release record'; END IF;
 IF onoff AND NOT EXISTS(SELECT FROM wc.rolling_ready WHERE edition=ed)
 THEN RAISE EXCEPTION 'edition not ready'; END IF;
 UPDATE wc.rolling_release SET published=onoff WHERE edition=ed;
 IF NOT onoff THEN
  INSERT INTO wc.rolling_catchup VALUES(ed) ON CONFLICT DO NOTHING;
 END IF;
END $$;
COMMIT;
