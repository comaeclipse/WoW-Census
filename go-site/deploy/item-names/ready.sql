-- Sample the bootstrapped dictionary against per-item snapshot winners.
-- Refuses if bootstrap has not finished. Does not publish.
SELECT wc.item_name_mark_ready(40);
