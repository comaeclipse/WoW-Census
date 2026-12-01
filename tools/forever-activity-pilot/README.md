# Production Armory rotation

The WoWCensus origin owns the PostgreSQL queue and runs the existing character page refresh every 15 minutes. It adds new identities to the queue daily. Each run samples eligible entries across the queue, prioritizes first attempts, and gives each available edition an opportunity to appear. The origin checks at most 400 identities per run and keeps their results, snapshots, and page refreshes in the existing production workflow.

The queue covers Retail, MoP Classic, Burning Crusade Anniversary, Classic Era, Hardcore, Season of Discovery, and Forever. A standard Armory request needs a supported API region, realm, and name. Forever uses the character's full name and region. The archived Forever beta has no configured live Armory namespace.

The US Worker receives authenticated profile requests from the origin. It handles US requests using its Blizzard client and forwards EU requests through a private service binding to the EU Worker. The EU Worker uses its separate Blizzard client. The origin handles KR and TW through its existing Blizzard adapter. The Workers use the shared `ARMORY_WORKER_KEY` secret for the origin bridge.

The US Worker also serves the live, password-protected production dashboard. It requires the `DASHBOARD_PASSWORD` Worker secret and the username `wowcensus`. The dashboard shows the latest run, region filters, and recent runs with character and endpoint statuses. Production reports are retained for seven days. The original fixed-cohort pilot data remains archived in its D1 tables.

Apply `production.sql` to the US D1 database. Deploy the Workers with their respective Wrangler configurations. Neither Worker needs a Cron Trigger because the origin's systemd timer drives the queue.

The daily auction refresh runs at 4:35 a.m. America/Chicago and logs separately to the origin journal.

The daily Forever professions refresh runs at 5:05 a.m. America/Chicago. It checks up to 1,000 Armory profiles, giving most slots to the oldest existing profession samples and some to profiles new to the sample. It rebuilds and purges the Forever Professions overview and every trade page in the deployed Forever profession catalog. Its systemd unit is `wowcensus-daily-professions.service`.

The Raider.IO discovery job runs at 5:20 a.m. America/Chicago. It rotates through Retail Mythic+ leaderboard pages for the current season in US, EU, KR, and TW. Newly discovered identities enter the Armory queue with separate provenance, and first checks use up to 10% of a refresh batch. The job does not write census sightings. Its systemd unit is `wowcensus-raiderio-discovery.service`.

The Blizzard discovery job runs at 5:35 a.m. America/Chicago. It reads every bracket advertised for the current MoP Classic PvP season and rotates through up to 50 guilds per region per edition in MoP Classic and Forever. It shares the discovery priority slots with Raider.IO. Its systemd unit is `wowcensus-blizzard-discovery.service`.
