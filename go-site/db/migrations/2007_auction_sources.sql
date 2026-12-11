CREATE TABLE IF NOT EXISTS marketlens_import.local_auction_snapshots (
 source_game text NOT NULL,game text NOT NULL,item_id bigint NOT NULL,captured_at bigint NOT NULL,
 name text,category text,item_source text,crafter text,quantity bigint,auctions bigint,sellers bigint,
 lowest bigint,median bigint,weighted_average bigint,top_seller_concentration bigint,source_sha256 text NOT NULL,
 PRIMARY KEY(source_game,game,item_id,captured_at));
CREATE INDEX IF NOT EXISTS ingest_auction_item_name ON marketlens_import.local_auction_snapshots(source_game,item_id,captured_at DESC);
CREATE TABLE marketlens_import.ingest_auction_documents (
 source_game text NOT NULL,game text NOT NULL,captured_at bigint NOT NULL,region text NOT NULL,
 house_id bigint NOT NULL,source_sha256 text NOT NULL,documents jsonb NOT NULL,
 PRIMARY KEY(source_game,game,captured_at));
CREATE TABLE marketlens_import.ingest_auction_state (
 source_game text NOT NULL,game text NOT NULL,last_captured bigint NOT NULL DEFAULT 0,
 active_capture text,lease_until timestamptz,PRIMARY KEY(source_game,game));
CREATE TABLE IF NOT EXISTS marketlens_import.forever_auction_houses (
 house_id integer PRIMARY KEY,economy smallint NOT NULL,faction text NOT NULL,
 client_ruleset smallint,ruleset text,confidence text NOT NULL,evidence text,
 updated_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS marketlens_import.forever_auction_house_markets (
 region text NOT NULL,house_id integer NOT NULL REFERENCES marketlens_import.forever_auction_houses,
 market text NOT NULL,verified_on date NOT NULL,evidence text,PRIMARY KEY(region,house_id));
GRANT SELECT,INSERT,UPDATE,DELETE ON marketlens_import.local_auction_snapshots,
 marketlens_import.ingest_auction_documents,marketlens_import.ingest_auction_state,
 marketlens_import.forever_auction_houses,marketlens_import.forever_auction_house_markets TO wc_ingest,wc_maint;
GRANT SELECT ON marketlens_import.local_auction_snapshots,marketlens_import.ingest_auction_documents,
 marketlens_import.ingest_auction_state,marketlens_import.forever_auction_houses,
 marketlens_import.forever_auction_house_markets TO wc_worker;

-- Seed only missing catalog rows, preserving every locally verified mapping.
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(110,1,'Alliance',2,'PvP','inferred','client AuctionHouseRedirect value 2 read in picker order; listings present in US CSVs') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(113,1,'Horde',NULL,'PvP','inferred','Horde house of economy 1; listings present in US CSVs') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(116,1,'Neutral',NULL,'PvP','inferred','Blackwater house of economy 1') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(111,2,'Alliance',3,'Normal','verified','2026-11-10: 42 exact rare listings vs addon scan of CAMWOW US2 Realm 5 PvE-Alliance; other houses <= 3. 2026-11-15 EU: 227 of 395 vs CAMWOW EU4 Realm 7 PvE-Alliance; other houses <= 4') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(114,2,'Horde',NULL,'Normal','verified','2026-11-10: 294 of 502 exact rare listings vs addon scan of CAMWOW US2 Realm 5 PvE-Horde; other houses <= 5. 2026-11-15 EU: 303 of 436 vs CAMWOW EU4 Realm 7 PvE-Horde; other houses <= 3') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(117,2,'Neutral',NULL,'Normal','inferred','Blackwater house of the verified Normal economy') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(112,3,'Alliance',5,'Hardcore','inferred','client AuctionHouseRedirect value 5 read in picker order; no listings in any US CSV (ruleset not launched)') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(115,3,'Horde',NULL,'Hardcore','inferred','Horde house of economy 3; no listings in any US CSV') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(118,3,'Neutral',NULL,'Hardcore','inferred','Blackwater house of economy 3') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(119,4,'Alliance',4,'Roleplay','inferred','client AuctionHouseRedirect value 4 read in picker order; listings present in US CSVs') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(120,4,'Horde',NULL,'Roleplay','inferred','Horde house of economy 4; listings present in US CSVs') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(121,4,'Neutral',NULL,'Roleplay','inferred','Blackwater house of economy 4') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(123,5,'Alliance',NULL,'Roleplay PvP','inferred','not in the client redirect table; the only remaining economy with US listings and RP-PvP the only remaining US ruleset') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(124,5,'Horde',NULL,'Roleplay PvP','inferred','Horde house of economy 5; listings present in US CSVs') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_houses(house_id,economy,faction,client_ruleset,ruleset,confidence,evidence) VALUES(125,5,'Neutral',NULL,'Roleplay PvP','inferred','Blackwater house of economy 5') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_house_markets VALUES('us',111,'CAMWOW US2 Realm 5 PvE-Alliance','2026-11-10','2026-11-10: 42 exact rare listings vs addon scan of CAMWOW US2 Realm 5 PvE-Alliance; other houses <= 3. 2026-11-15 EU: 227 of 395 vs CAMWOW EU4 Realm 7 PvE-Alliance; other houses <= 4') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_house_markets VALUES('us',114,'CAMWOW US2 Realm 5 PvE-Horde','2026-11-10','2026-11-10: 294 of 502 exact rare listings vs addon scan of CAMWOW US2 Realm 5 PvE-Horde; other houses <= 5. 2026-11-15 EU: 303 of 436 vs CAMWOW EU4 Realm 7 PvE-Horde; other houses <= 3') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_house_markets VALUES('eu',111,'eu:forever:CAMWOW EU4 Realm 7 PvE-Alliance','2026-11-15','2026-11-15: 227 of 395 exact rare listings vs addon scan of CAMWOW EU4 Realm 7 PvE-Alliance (20:38 UTC) and the EU API at 21:38 UTC; other houses <= 4; 112/115 empty in EU too') ON CONFLICT DO NOTHING;
INSERT INTO marketlens_import.forever_auction_house_markets VALUES('eu',114,'eu:forever:CAMWOW EU4 Realm 7 PvE-Horde','2026-11-15','2026-11-15: 303 of 436 exact rare listings vs addon scan of CAMWOW EU4 Realm 7 PvE-Horde (21:47 UTC) and the EU API at 21:49 UTC; other houses <= 3') ON CONFLICT DO NOTHING;
