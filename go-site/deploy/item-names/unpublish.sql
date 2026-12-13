-- Return readers to the previous snapshot queries. Keeps the table, trigger
-- and bootstrap progress. The web process may serve its previous name map
-- for up to ten minutes.
SELECT wc.item_name_unpublish();
