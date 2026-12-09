# Homepage activity totals

`home-observations-pg.sql` owns the cached homepage character totals. `seen_7d`
counts distinct character identities with retained activity in `(calculated_at -
168 hours, calculated_at]`. `prior_7d` uses the immediately preceding 168 hours.
They use the same calculation timestamp across every edition. The daily sparkline
continues to show UTC calendar dates.

Activity means a census sighting, inspection, retained auction observation, or an
actual last-login timestamp. An API fetch or roster discovery only establishes
that a character is tracked; it does not establish recent player activity.
Inputs that only retain a date still have date-level precision; the rolling
calculation cannot recover an unrecorded time of day.

The census/external baseline caches deduplicated timestamps from the last 14 days
plus the boundary UTC date. It rebuilds once per UTC date (revision `daily-v2:<built
epoch>`), not after every import: the rebuild reads ~9M identities and was most of
the server's query time when it ran after each import. Each refresh adds the census
and external rows observed since the baseline was built
(`home_observation_add_census_rows(..., since)`), evaluates every timestamp against
its current rolling cutoffs, overlays live Armory data, and subtracts overlapping
baseline entries. A late upload of sightings older than the baseline build waits
for the next day's rebuild.
The timestamp cache and published totals change in the same transaction.

Install the SQL through the normal database setup. For an existing installation,
the additive `activity` column, timestamp helper functions, aggregate, and updated
`refresh_homepage_observations()` can be installed without replaying roster
trigger backfills. The `daily-v2:` baseline revision prefix forces the initial rebuild. The existing homepage service also refreshes
the origin HTML and purges the public homepage cache after a successful run.
Production allows 20 minutes for the query and 22 minutes for its service, so a
full baseline rebuild can finish; overlapping refreshes still skip via the
existing advisory lock.

Run `psql -X -v ON_ERROR_STOP=1 -d DATABASE -f
tools/test-home-observations-rolling-pg.sql` after installation to check cutoff
boundaries, midnight behavior, deduplication, and roster exclusion. The test
transaction rolls back.
