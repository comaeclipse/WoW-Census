-- Production builds this index concurrently under maintenance admission.
-- Fresh databases build it normally in their migration transaction.
CREATE INDEX rolling_edition_seek ON wc.character_identity(edition,id);
