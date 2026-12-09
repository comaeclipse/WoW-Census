# Guild pages from imported Armory data

Apply `armory-guild-catalog-pg.sql` to the production database as its owner when
deploying the PHP guild catalog lookup and updated Armory cache worker. It
backfills existing non-Forever guild identities and installs triggers on
`character_armory_profiles` and `blizzard_guild_rosters`. Imports register guilds
in the same transaction as the source data, independently of census sightings.
The existing Forever guild identity and roster handling remains in place.

Guild pages resolve directly from the catalog when the census index has no
entry. The directory also includes imported guilds. Membership still uses the
shared activity cutoff; a roster entry alone does not establish recent activity.
No census observations are manufactured.

Subsequent imports queue guild pages and edition guild directories in
`hourly_armory_cache`; the scheduled Armory worker refreshes and purges those
URLs along with character pages. Pages are renderable immediately; previously
cached directory HTML updates when that worker processes its queue.

Run `test-armory-guild-catalog-pg.sql` against the migrated database with
`psql -v ON_ERROR_STOP=1`. It checks roster-only discovery, profile enrichment,
deduplication and refresh queueing, and rolls back all fixtures.
