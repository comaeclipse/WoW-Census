-- Auction-house snapshot retention.
--
-- local_auction_snapshots keeps every scan of every realm (Retail alone ~650k rows a day). The last
-- `keep_days` days keep every scan; before that each item keeps one scan per realm per calendar month
-- (UTC): the latest one older than the cutoff. As days age out, a month's earlier keeper gives way to a
-- later one, so a finished month ends with its last scan. Item pages chart whatever rows remain.
--
-- CALL marketlens_import.auction_snapshot_retention();             -- nightly: the last ~2 months only
-- CALL marketlens_import.auction_snapshot_retention(7, true);      -- every month since the start
-- One realm (game) per transaction; each walks the primary key (source_game, game, item_id, captured_at).

CREATE OR REPLACE PROCEDURE marketlens_import.auction_snapshot_retention(keep_days integer DEFAULT 7, full_history boolean DEFAULT false)
LANGUAGE plpgsql AS $$
DECLARE
  cutoff bigint := extract(epoch FROM now() - make_interval(days => keep_days))::bigint;
  lower_bound bigint := CASE WHEN full_history THEN 0 ELSE
    extract(epoch FROM date_trunc('month', (now() - make_interval(days => keep_days + 31)) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')::bigint END;
  r record; n bigint; total bigint := 0; games integer := 0;
BEGIN
  FOR r IN SELECT DISTINCT source_game, game FROM marketlens_import.local_auction_snapshots ORDER BY 1, 2 LOOP
    DELETE FROM marketlens_import.local_auction_snapshots a
    USING (
      SELECT item_id, captured_at,
             row_number() OVER (PARTITION BY item_id, date_trunc('month', to_timestamp(captured_at) AT TIME ZONE 'UTC')
                                ORDER BY captured_at DESC) AS rn
      FROM marketlens_import.local_auction_snapshots
      WHERE source_game = r.source_game AND game = r.game AND captured_at >= lower_bound AND captured_at < cutoff
    ) x
    WHERE x.rn > 1 AND a.source_game = r.source_game AND a.game = r.game
      AND a.item_id = x.item_id AND a.captured_at = x.captured_at;
    GET DIAGNOSTICS n = ROW_COUNT;
    total := total + n; games := games + 1;
    COMMIT;
  END LOOP;
  RAISE NOTICE 'auction retention: % rows removed across % realms (every scan kept after %)', total, games, to_timestamp(cutoff);
END $$;
ALTER PROCEDURE marketlens_import.auction_snapshot_retention(integer, boolean) OWNER TO wowcensus;
