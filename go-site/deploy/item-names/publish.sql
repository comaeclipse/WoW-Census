-- Switch website and auction name lookups to the dictionary.
-- Refuses unless ready.sql has succeeded.
SELECT wc.item_name_publish();
