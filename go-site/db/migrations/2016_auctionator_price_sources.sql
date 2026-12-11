CREATE TABLE IF NOT EXISTS marketlens_import.auctionator_price_days (
        edition text NOT NULL, region text NOT NULL, economy text NOT NULL, faction text NOT NULL,
        item_key text NOT NULL, item_id integer NOT NULL, day date NOT NULL,
        low_unit bigint NOT NULL, high_unit bigint NOT NULL, available integer,
        install text NOT NULL, source_sha256 text NOT NULL,
        PRIMARY KEY (edition, region, economy, faction, item_key, day, install));
CREATE TABLE IF NOT EXISTS marketlens_import.auctionator_price_sources (
        sha256 text PRIMARY KEY, receipt_id text, install text NOT NULL, edition text NOT NULL,
        region text NOT NULL, region_basis text NOT NULL, buckets text[] NOT NULL,
        item_days integer NOT NULL, rows_written integer NOT NULL,
        uploaded_at timestamptz, imported_at timestamptz NOT NULL DEFAULT now());
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.auctionator_price_days,marketlens_import.auctionator_price_sources TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.auctionator_price_days,marketlens_import.auctionator_price_sources TO wc_worker;
