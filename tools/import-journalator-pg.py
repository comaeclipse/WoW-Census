#!/usr/bin/env python3
"""Import Journalator / TSM / Auctionator ledgers into PostgreSQL.

    python -B tools/import-journalator-pg.py PATH [PATH ...] [--region us] [--dry-run]

PATH can be:
  * a Journalator.lua SavedVariables file (the add-on's own save; its logs are an
    encoded blob that tools/journalator_decode.py unpacks as data),
  * a WoWCensus.lua save written with "Collect other addon data" on (WoWCensusDB.market:
    Journalator sections, TSM sales/buys/expired/cancelled, Auctionator posting history;
    WoWCensusDB.auctionLog since add-on 0.1.16: the add-on's own listings, "buyer found" and
    "expired" messages, cancels and auction mail, stored as WoWCensus:* sections),
  * a companion upload (JournalatorEntries = decoded logs, TSMAccounting = TSM rows),
  * a folder, searched for all of these (companion upload stages included; a sibling
    <name>.json manifest supplies the edition).

The edition comes from the install path (_forever_, _anniversary_, ...), the upload
manifest, or WoWCensusDB.market.game. The region comes from WoWCensusDB.market.region,
--region, or the realm's known region in census_collection_realms; a file whose region
cannot be decided is refused.

Raw Journalator rows get the same cleanup as WoWCensus's own copy (Market.lua): other
players' names (buyer, trade partner, mail sender/recipient, crafting notes) are dropped,
item links become itemString + itemID, source{character,realm,faction} is flattened and
`time` becomes `t`. Both routes therefore yield identical rows, so a sale seen in a raw
Journalator file and again in a WoWCensus copy is stored once. Identical events in the
same second (13 Coarse Thread vendored at once) are kept apart by an occurrence number.
Fields only some copies carry (IDENTITY_DROP: a training row's trainer specialty) are left
out of the event's identity, so both copies still match.

Tables (schema marketlens_import, created on first run):
  addon_ledger_sources  one row per imported file (sha256), like local_source_files
  addon_ledger_events   every event: edition, region, realm, faction, character, section,
                        t, item_id, item_name, quantity, money, row (jsonb, names removed)
  addon_auction_sales   derived: each completed AH sale (Journalator Invoices as seller,
                        TSM Sales), its unit price, and when we have the matching posting,
                        posted_at and seconds_to_sell. Rebuilt for every touched character.

One transaction; --dry-run rolls it back after the report. A file whose SHA-256 is
already in addon_ledger_sources is skipped.
"""

import argparse
import hashlib
import importlib.util
import json
import re
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent


def _load(name, file):
    spec = importlib.util.spec_from_file_location(name, REPO / "tools" / file)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


pg = _load("import_pg", "import-savedvariables-pg.py")
jdec = _load("journalator_decode", "journalator_decode.py")
legacy = pg.legacy

# Journalator / companion-upload / install-path edition names -> site edition.
EDITIONS = {
    "_forever_": "forever", "_anniversary_": "tbc-anniversary", "_classic_": "mop-classic",
    "_classic_era_": "classic-era", "_retail_": "retail",
    "forever": "forever", "anniversary": "tbc-anniversary", "tbc-anniversary": "tbc-anniversary",
    "classic": "mop-classic", "mop-classic": "mop-classic", "classic_era": "classic-era",
    "classic-era": "classic-era", "sod": "sod", "hardcore": "hardcore", "retail": "retail",
}
REGIONS = ("us", "eu", "kr", "tw", "cn")
# Fields WoWCensus's Market.lua never copies: other players' names and free text.
PRIVATE = {"playerName", "player", "recipient", "sender", "subject", "text",
           "crafterName", "crafterNote", "customerNote", "otherPlayer"}
MAX_DEPTH = 6
SALE_WINDOW = 48 * 3600 + 3600   # longest auction plus slack for clock skew
MAIL_DELAY = 3600                # outside Retail and Forever, auction gold arrives by mail an hour after the sale
LIVE_SALE_GAP = 600              # TSM time this far before the invoice = TSM saw the sale happen


def clean_item(link):
    m = re.search(r"(item:[^|]*)", link or "")
    if not m:
        return None, None
    s = re.sub(r"Player-\d+-[0-9A-Fa-f]+", "", m.group(1)).rstrip(":")
    n = re.match(r"^item:(\d+)", s)
    return s, int(n.group(1)) if n else None


def copy_value(v, depth=0):
    """Python twin of Market.lua copyValue(): names out, links -> itemString/itemID."""
    if isinstance(v, list):
        return [copy_value(x, depth + 1) for x in v] if depth <= MAX_DEPTH else None
    if not isinstance(v, dict):
        return v
    if depth > MAX_DEPTH:
        return None
    out = {}
    for k, x in v.items():
        if k in PRIVATE:
            continue
        if isinstance(k, str) and isinstance(x, str) and k.endswith("Link"):
            s, i = clean_item(x)
            out[k[:-4] + "String"], out[k[:-4] + "ID"] = s, i
        elif k == "guid" and isinstance(x, str) and x.startswith("Player-"):
            continue
        else:
            out[k] = copy_value(x, depth + 1)
    return out


def canon(v):
    """Stable form for hashing: no None, no empty containers, lists kept in order."""
    if isinstance(v, dict):
        out = {str(k): canon(x) for k, x in v.items()}
        return {k: x for k, x in sorted(out.items()) if x not in (None, {}, [])}
    if isinstance(v, list):
        return [canon(x) for x in v]
    if isinstance(v, float) and v.is_integer():
        return int(v)
    return v


# Fields one copy of an event has and another lacks: Journalator builds differ on whether a
# training row carries the trainer's specialty ("group": Restoration) and title (trainer.group).
IDENTITY_DROP = {"TrainingCosts": (("group",), ("trainer", "group"))}


def identity(section, row):
    """canon(row) without the fields that differ between copies of the same event."""
    out = canon(row)
    for path in IDENTITY_DROP.get(section, ()):
        node = out
        for k in path[:-1]:
            node = node.get(k) if isinstance(node, dict) else None
        if isinstance(node, dict):
            node.pop(path[-1], None)
    return canon(out)


def journalator_row(raw):
    """A raw Journalator log entry in WoWCensus's copied shape."""
    row = copy_value(raw)
    src = raw.get("source") if isinstance(raw.get("source"), dict) else {}
    row.pop("source", None)
    row["char"], row["realm"], row["faction"] = src.get("character"), src.get("realm"), src.get("faction")
    row["t"] = raw.get("time")
    row.pop("time", None)
    return row


def to_int(v):
    try:
        return int(v) if v is not None and v != "" else None
    except (TypeError, ValueError):
        try:
            return int(float(v))
        except (TypeError, ValueError):
            return None


NATIVE_KINDS = {"post", "sold", "expired", "cancelled", "mail", "owned"}
# The server ID from the auction log's GUID key, for a row whose realm was recorded blank. It is
# taken off the row before the row is keyed or stored.
SERVER_HINT = "\0server"


def native_auction_rows(log):
    """WoWCensusDB.auctionLog: the add-on's own record of this character's listings, sales and auction mail."""
    out = []
    for log_key, entry in (log.items() if isinstance(log, dict) else []):
        if not isinstance(entry, dict):
            continue
        server = re.search(r":Player-(\d+)-", str(log_key))
        rows = entry.get("rows") or {}
        for r in (rows.values() if isinstance(rows, dict) else rows):
            if not isinstance(r, dict) or r.get("kind") not in NATIVE_KINDS:
                continue
            r = {k: v for k, v in r.items() if k not in ("base",)}
            r["itemName"] = r.pop("name", None)
            r["char"], r["realm"], r["faction"] = entry.get("char"), entry.get("realm"), entry.get("faction")
            if server and not r["realm"]:
                r[SERVER_HINT] = int(server.group(1))
            out.append(("WoWCensus:" + r["kind"], r))
    return out

def measures(section, row):
    """(item_id, item_name, quantity, money) for the common columns."""
    item = to_int(row.get("itemID"))
    name = row.get("itemName")
    qty = to_int(row.get("count") if row.get("count") is not None else row.get("qty"))
    if section == "Invoices":
        money = to_int(row.get("value"))
    elif section == "Posting":
        money = to_int(row.get("buyout"))
    elif section == "Vendoring":
        unit = to_int(row.get("unitPrice"))
        money = unit * (qty or 1) if unit is not None else None
    elif section == "Questing":
        money = to_int(row.get("rewardMoney"))
    elif section == "Trades":
        money = (to_int(row.get("moneyIn")) or 0) - (to_int(row.get("moneyOut")) or 0)
    elif section.startswith("TSM:"):
        price = to_int(row.get("price"))
        money = price * (qty or 1) if price is not None else None
    elif section.startswith("WoWCensus:"):
        money = to_int(row.get("bid") if section == "WoWCensus:mail" else row.get("buyout"))
    elif section == "Auctionator:Posting":
        price = to_int(row.get("price"))
        money = price * (qty or 1) if price is not None else None
    else:
        money = to_int(row.get("money") if row.get("money") is not None else row.get("value"))
    return item, name, qty, money


def lua_tables(path):
    """WoWCensusDB as JSON via the repository's SavedVariables reader (data only)."""
    js = ("const {readSavedVariables}=require(process.argv[1]);"
          "const v=readSavedVariables(process.argv[2]);"
          "process.stdout.write(JSON.stringify({market:v.market||null,auctionLog:v.auctionLog||null,realms:Object.keys(v.realms||{})}));")
    out = subprocess.run(["node", "-e", js, str(REPO / "tools" / "savedvariables.js"), str(path)],
                         capture_output=True, check=True, timeout=600)
    return json.loads(out.stdout)


def edition_from_path(path):
    for part in Path(path).parts:
        if part in EDITIONS and part.startswith("_"):
            return EDITIONS[part]
    manifest = Path(path).with_suffix(".json")
    if manifest.exists():
        try:
            e = json.loads(manifest.read_text(encoding="utf-8")).get("edition")
            if e in EDITIONS:
                return EDITIONS[e]
        except (OSError, ValueError):
            pass
    return None


def lua_var(path, name):
    """One named SavedVariables table as JSON via the repository's reader (data only)."""
    js = ("const {readSavedVariables}=require(process.argv[1]);"
          "process.stdout.write(JSON.stringify(readSavedVariables(process.argv[2],process.argv[3])));")
    out = subprocess.run(["node", "-e", js, str(REPO / "tools" / "savedvariables.js"), str(path), name],
                         capture_output=True, check=True, timeout=600)
    return json.loads(out.stdout)


def tsm_rows(tsm):
    rows = []
    for r in (tsm.values() if isinstance(tsm, dict) else tsm):
        if isinstance(r, dict) and r.get("kind"):
            r = dict(r)
            # TSM realm keys carry the faction ("Whitemane - Alliance"); keep the realm name.
            realm = str(r.get("realm") or "")
            fm = re.match(r"^(.*?)\s*-\s*(Alliance|Horde|Neutral)$", realm)
            if fm:
                r["realm"] = fm.group(1)
                r.setdefault("faction", fm.group(2))
            r.pop("player", None)
            rows.append(("TSM:" + r.pop("kind"), r))
    return rows


TSM_KINDS = {"Sales": "sale", "Buys": "buy", "Expired": "expired", "Cancelled": "cancelled"}


def tsm_num(v):
    """Lua tonumber() for TSM's CSV fields: None when blank or not a number."""
    try:
        f = float(v)
    except (TypeError, ValueError):
        return None
    return int(f) if f.is_integer() else f


def tsm_raw_rows(db):
    """TradeSkillMaster's own save (r@<realm>@internalData@csv<Kind> CSV strings) in the
    shape WoWCensus's Market.lua CollectTSM copies, so both routes hash to the same events."""
    rows = []
    for key, value in (db or {}).items():
        m = re.match(r"^r@(.*?)@internalData@csv([A-Za-z]+)$", str(key))
        label = m and TSM_KINDS.get(m.group(2))
        if not label or not isinstance(value, str):
            continue
        lines = [line for line in value.split("\n") if line]
        if not lines:
            continue
        header = lines[0].split(",")
        for line in lines[1:]:
            rec = dict(zip(header, line.split(",")))
            t = tsm_num(rec.get("time"))
            if t is None:
                continue
            item = rec.get("itemString")
            im = re.match(r"^i:(\d+)", item or "")
            rows.append({"kind": label, "realm": m.group(1), "t": t, "item": item,
                         "itemID": int(im.group(1)) if im else None,
                         "stack": tsm_num(rec.get("stackSize")), "qty": tsm_num(rec.get("quantity")),
                         "price": tsm_num(rec.get("price")), "char": rec.get("player"),
                         "source": rec.get("source")})
    return rows


def rows_from_file(path):
    """(kind, edition or None, region or None, [(section, row)]) for one file."""
    head = Path(path).read_bytes()[:4096].lstrip()
    # Watcher session saves open with "-- WoW Census session save: ..." comment lines.
    while head.startswith(b"--"):
        head = head.split(b"\n", 1)[1].lstrip() if b"\n" in head else b""
    if head.startswith(b"JOURNALATOR_") or b"\nJOURNALATOR_" in Path(path).read_bytes()[:200000]:
        rows = []
        for store in jdec.read_archive(path).values():
            logs = store["logs"]
            if not isinstance(logs, dict):
                continue
            for section, entries in logs.items():
                if isinstance(entries, list):
                    rows += [(section, journalator_row(e)) for e in entries if isinstance(e, dict)]
        return "journalator", edition_from_path(path), None, rows
    if head.startswith(b"WoWCensusDB"):
        data = lua_tables(path)
        m = data.get("market") or {}
        rows = []
        for section, entries in (m.get("journalator") or {}).items():
            vals = entries.values() if isinstance(entries, dict) else entries
            rows += [(section, dict(r)) for r in vals if isinstance(r, dict)]
        tsm = m.get("tsm") or {}
        rows += tsm_rows(tsm)
        auc = m.get("auctionator") or {}
        for r in (auc.values() if isinstance(auc, dict) else auc):
            if isinstance(r, dict):
                r = dict(r)
                r["itemID"] = to_int(r.get("key")) if str(r.get("key", "")).isdigit() else None
                rows.append(("Auctionator:Posting", r))
        rows += native_auction_rows(data.get("auctionLog") or {})
        game = m.get("game") or next((e.get("identity", {}).get("game") for e in (data.get("auctionLog") or {}).values()
                                      if isinstance(e, dict)), None)
        region = m.get("region") if m.get("region") in REGIONS else next(
            (e.get("identity", {}).get("region") for e in (data.get("auctionLog") or {}).values()
             if isinstance(e, dict) and e.get("identity", {}).get("region") in REGIONS), None)
        edition = EDITIONS.get(game) or edition_from_path(path)
        return "wowcensus", edition, region, rows
    # Companion uploads: Journalator logs already decoded, and TSM accounting rows.
    if head.startswith(b"JournalatorEntries"):
        rows = []
        for section, entries in lua_var(path, "JournalatorEntries").items():
            vals = entries.values() if isinstance(entries, dict) else entries
            rows += [(section, journalator_row(e)) for e in vals if isinstance(e, dict)]
        return "journalator", edition_from_path(path), None, rows
    if head.startswith(b"TSMAccounting"):
        return "tsm", edition_from_path(path), None, tsm_rows(lua_var(path, "TSMAccounting"))
    if head.startswith(b"TradeSkillMasterDB"):
        return "tsm", edition_from_path(path), None, tsm_rows(tsm_raw_rows(lua_var(path, "TradeSkillMasterDB")))
    return None, None, None, []


def schema(cur):
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.addon_ledger_sources (
        sha256 text PRIMARY KEY, kind text NOT NULL, path text NOT NULL, edition text, region text,
        rows integer NOT NULL, new_rows integer NOT NULL, imported_at timestamptz NOT NULL DEFAULT now())""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.addon_ledger_events (
        event_key text PRIMARY KEY,
        edition text NOT NULL, source_game text NOT NULL, region text NOT NULL,
        realm text, faction text, character text,
        section text NOT NULL, t bigint NOT NULL,
        item_id integer, item_name text, quantity integer, money bigint,
        row jsonb NOT NULL, source_sha256 text NOT NULL,
        imported_at timestamptz NOT NULL DEFAULT now())""")
    cur.execute("""CREATE INDEX IF NOT EXISTS addon_ledger_events_item
        ON marketlens_import.addon_ledger_events (source_game, item_id, t DESC) WHERE item_id IS NOT NULL""")
    cur.execute("""CREATE INDEX IF NOT EXISTS addon_ledger_events_section
        ON marketlens_import.addon_ledger_events (source_game, section, t DESC)""")
    cur.execute("""CREATE INDEX IF NOT EXISTS addon_ledger_events_who
        ON marketlens_import.addon_ledger_events (edition, region, realm, character)""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.addon_auction_sales (
        event_key text PRIMARY KEY REFERENCES marketlens_import.addon_ledger_events(event_key) ON DELETE CASCADE,
        edition text NOT NULL, source_game text NOT NULL, region text NOT NULL,
        realm text, faction text, item_id integer, item_name text,
        quantity integer NOT NULL, total bigint NOT NULL, unit_price bigint NOT NULL,
        sold_at bigint NOT NULL, posted_at bigint, seconds_to_sell integer, origin text NOT NULL)""")
    cur.execute("""CREATE INDEX IF NOT EXISTS addon_auction_sales_item
        ON marketlens_import.addon_auction_sales (source_game, item_id, sold_at DESC)""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.addon_loot_sources (
        event_key text PRIMARY KEY REFERENCES marketlens_import.addon_ledger_events(event_key) ON DELETE CASCADE,
        edition text NOT NULL, source_game text NOT NULL, region text NOT NULL,
        kind text NOT NULL, source_id bigint NOT NULL, source_name text, t bigint NOT NULL, money bigint)""")
    cur.execute("""CREATE INDEX IF NOT EXISTS addon_loot_sources_source
        ON marketlens_import.addon_loot_sources (source_game, kind, source_id)""")
    cur.execute("""CREATE TABLE IF NOT EXISTS marketlens_import.addon_loot_items (
        event_key text NOT NULL REFERENCES marketlens_import.addon_loot_sources(event_key) ON DELETE CASCADE,
        source_game text NOT NULL, item_id integer NOT NULL, quantity integer NOT NULL,
        PRIMARY KEY (event_key, item_id))""")
    cur.execute("""CREATE INDEX IF NOT EXISTS addon_loot_items_item
        ON marketlens_import.addon_loot_items (source_game, item_id)""")
    cur.execute("""CREATE INDEX IF NOT EXISTS addon_auction_sales_realm
        ON marketlens_import.addon_auction_sales (source_game, region, realm, faction, sold_at DESC)""")


def market_regions(cur, source_game, cache):
    """{lower realm: {regions}} from the site's market keys; an unprefixed key is US."""
    if ("markets", source_game) not in cache:
        cur.execute("SELECT DISTINCT game FROM marketlens_import.datasets WHERE source_game=%s", (source_game,))
        out = defaultdict(set)
        for (game,) in cur.fetchall():
            m = re.match(r"^realm:(?:(us|eu|kr|tw|cn):[^:]+:)?(.+)-(?:Alliance|Horde|Neutral)$", game)
            if m:
                out[m.group(2).lower()].add(m.group(1) or "us")
        cache[("markets", source_game)] = out
    return cache[("markets", source_game)]


def region_for(cur, edition, realm, cache):
    """The realm's region, or None when it can't be told apart (same name in two regions)."""
    key = (edition, realm)
    if key in cache:
        return cache[key]
    name = realm or ""
    m = re.match(r"^CAMWOW\s+(US|EU|KR|TW)\d", name, re.I)
    found = {m.group(1).lower()} if m else set()
    if edition == "retail":
        # Blizzard's own realm list, not collected rows: retail collection regions have known mislabels.
        if "retail-list" not in cache:
            data = json.loads((REPO / "laragon-php" / "src" / "retail-connected-realms.json").read_text(encoding="utf-8"))
            names = defaultdict(set)
            for reg in ("us", "eu"):
                for cr in data.get(reg, []):
                    for r in cr.get("realms", []):
                        names[r["name"].lower()].add(reg)
            cache["retail-list"] = names
        found = set(cache["retail-list"].get(name.lower(), ()))
        if not found and re.search(r"[가-힣]", name):
            found = {"kr"}
        elif not found and re.search(r"[一-鿿]", name):
            found = {"tw"}
        cache[key] = found.pop() if len(found) == 1 else None
        return cache[key]
    if not found:
        cur.execute("""SELECT DISTINCT region FROM marketlens_import.census_collection_realms
            WHERE source_game=%s AND lower(realm_name)=lower(%s)""", (legacy.SOURCES[edition], name))
        found = {r[0] for r in cur.fetchall()}
    if not found:
        found = set(market_regions(cur, legacy.SOURCES[edition], cache).get(name.lower(), ()))
    if not found and re.search(r"[가-힣]", name):
        found = {"kr"}
    elif not found and re.search(r"[一-鿿]", name):
        found = {"tw"}
    cache[key] = found.pop() if len(found) == 1 else None
    return cache[key]


def character_region(cur, edition, char, realm, cache):
    """The census's own sighting of this character on this realm, if it is in one region only."""
    if not char or not realm:
        return None
    key = ("char", edition, char, realm)
    if key not in cache:
        cur.execute("""SELECT DISTINCT collection_region FROM marketlens_import.characters_with_region
            WHERE source_game=%s AND name=%s AND realm=%s AND collection_region IS NOT NULL""",
                    (legacy.SOURCES[edition], char, realm))
        found = {r[0] for r in cur.fetchall()}
        if not found and edition == "forever":
            found = forever_ruleset_regions(cur, char, realm)
        cache[key] = found.pop() if len(found) == 1 else None
    return cache[key]


FOREVER_REALM = re.compile(r"^CAMWOW\s+(US|EU|KR|TW|AU)\d*\s+(?:Realm|서버)\s+\d+\s+(RP PvP|PvP|PvE|RP)$", re.I)


def forever_character_realm(cur, char, faction, cache, ruleset=None):
    """Forever add-ons can record a blank realm (the client reports it late), and TSM and some
    Journalator rows name only the ruleset ("Normal", "PvP"). The census's own sightings of the
    player name it: every sighting of this character (and faction, and ruleset) in one region and
    one ruleset, the realm it was seen on last. Returns (realm, faction), the faction from the
    sightings when the row has none and they agree on one; None when the sightings disagree."""
    if not char:
        return None
    key = ("forever-realm", char, faction, ruleset)
    if key not in cache:
        cur.execute("""SELECT realm, game, max(last_seen) FROM marketlens_import.characters_with_region
            WHERE source_game='forever' AND name=%s AND coalesce(realm,'') <> '' GROUP BY 1, 2""", (char,))
        rows = [r for r in cur.fetchall() if FOREVER_REALM.match(r[0])
                and (faction not in ("Alliance", "Horde") or (r[1] or "").endswith("-" + faction))
                and (ruleset is None or FOREVER_REALM.match(r[0]).group(2).lower() == ruleset.lower())]
        groups = {(m.group(1).lower(), m.group(2).lower()) for m in (FOREVER_REALM.match(r[0]) for r in rows)}
        if len(groups) != 1:
            cache[key] = None
        else:
            realm = max(rows, key=lambda r: r[2] or 0)[0]
            if faction in ("Alliance", "Horde"):
                found = faction
            else:
                sides = {s for s in ("Alliance", "Horde") for r in rows if (r[1] or "").endswith("-" + s)}
                found = sides.pop() if len(sides) == 1 else None
            cache[key] = (realm, found)
    return cache[key]


def ledger_character_realm(cur, region, char, faction, ruleset, cache):
    """For a character the census has never seen: the realm its own ledger rows name in full.
    Journalator keeps the full name ("Keshier Goldmourne"), the WoWCensus add-on only the first
    ("Keshier"), so the full name is tried first, then the first name. Only rows in the same
    region, ruleset and (when known) faction count, and they must all name one realm."""
    if not char:
        return None
    key = ("ledger-realm", region, char, faction, ruleset)
    if key not in cache:
        cache[key] = None
        for who, sql in ((char, "character = %s"), (first_name(char), "lower(split_part(character, ' ', 1)) = %s")):
            cur.execute(f"""SELECT realm, faction FROM marketlens_import.addon_ledger_events
                WHERE edition='forever' AND region=%s AND {sql} AND coalesce(realm,'') <> ''
                GROUP BY 1, 2""", (region, who))
            rows = [(r, f) for r, f in cur.fetchall() if FOREVER_REALM.match(r)
                    and (ruleset is None or FOREVER_REALM.match(r).group(2).lower() == ruleset.lower())
                    and (faction not in ("Alliance", "Horde") or f == faction)]
            if not rows:
                continue
            realms = {r for r, _ in rows}
            sides = {f for _, f in rows if f in ("Alliance", "Horde")}
            if len(realms) == 1:
                side = faction if faction in ("Alliance", "Horde") else (sides.pop() if len(sides) == 1 else None)
                cache[key] = (realms.pop(), side)
            break
    return cache[key]


def server_realm(cur, server, cache):
    """The Forever realm the census knows for a server ID (the number in a player GUID)."""
    if not server:
        return None
    key = ("server-realm", server)
    if key not in cache:
        cur.execute("""SELECT DISTINCT realm_name FROM marketlens_import.census_collection_realms
            WHERE source_game='forever' AND realm_id=%s AND coalesce(realm_name,'') <> ''""", (server,))
        names = {r[0] for r in cur.fetchall()}
        cache[key] = names.pop() if len(names) == 1 else None
    return cache[key]


def source_servers(cur, sha, cache):
    """character -> server ID from the auction log keys of the stored file a row came from."""
    key = ("source-servers", sha)
    if key not in cache:
        cache[key] = {}
        cur.execute("SELECT path FROM marketlens_import.addon_ledger_sources WHERE sha256=%s", (sha,))
        found = cur.fetchone()
        if found and Path(found[0]).exists():
            try:
                log = lua_tables(found[0]).get("auctionLog") or {}
            except (subprocess.CalledProcessError, ValueError):
                log = {}
            for log_key, entry in log.items():
                server = re.search(r":Player-(\d+)-", str(log_key))
                if server and isinstance(entry, dict) and entry.get("char"):
                    cache[key][entry["char"]] = int(server.group(1))
    return cache[key]


def blank_bucket_names(path, region, faction):
    """Lowercase names of the characters a save's blank-realm census buckets ("us:forever:-Horde") saw."""
    js = ("const {readSavedVariables}=require(process.argv[1]);"
          "const v=readSavedVariables(process.argv[2]);const out={};"
          "for(const [k,b] of Object.entries(v.realms||{})){if(!/^[a-z]+:forever:-/.test(k))continue;"
          "out[k]=Object.values((b&&b.population&&b.population.characters)||{}).map(c=>c&&c.name).filter(Boolean);}"
          "process.stdout.write(JSON.stringify(out));")
    out = subprocess.run(["node", "-e", js, str(REPO / "tools" / "savedvariables.js"), str(path)],
                         capture_output=True, check=True, timeout=600)
    names = set()
    for key, found in json.loads(out.stdout).items():
        bucket_region, _, bucket_faction = key.partition(":forever:-")
        if bucket_region == region and (faction not in ("Alliance", "Horde") or bucket_faction == faction):
            names.update(n.lower() for n in found)
    return names


SAVE_RULESET_MIN_VOTES = 20
SAVE_RULESET_MIN_SHARE = 0.75


def save_ruleset(cur, sha, region, faction, cache):
    """Last resort for a Forever client that never reports its realm (GetRealmName is blank and the
    census knows no realm for its server ID): the ruleset most of the characters its census saw
    belong to, as a ruleset-only realm ("RP"), which the site already shows as a market ("US RP").
    Characters are counted on their known realms; Oceanic realms count as their own region, so an
    Oceanic majority names nothing. Needs SAVE_RULESET_MIN_VOTES named characters and one ruleset
    holding SAVE_RULESET_MIN_SHARE of them."""
    key = ("save-ruleset", sha, region, faction)
    if key in cache:
        return cache[key]
    cache[key] = None
    cur.execute("SELECT path FROM marketlens_import.addon_ledger_sources WHERE sha256=%s", (sha,))
    found = cur.fetchone()
    if not found or not Path(found[0]).exists():
        return None
    try:
        names = blank_bucket_names(found[0], region, faction)
    except (subprocess.CalledProcessError, ValueError):
        return None
    if not names:
        return None
    cur.execute("""SELECT realm, count(*) FROM marketlens_import.characters
        WHERE source_game='forever' AND lower(name) = ANY(%s) GROUP BY 1""", (sorted(names),))
    votes = defaultdict(int)
    for realm, n in cur.fetchall():
        m = FOREVER_REALM.match(realm or "")
        if m:
            votes[(m.group(1).lower(), FOREVER_RULESETS[m.group(2).lower()])] += n
    total = sum(votes.values())
    if total < SAVE_RULESET_MIN_VOTES:
        return None
    (vote_region, ruleset), n = max(votes.items(), key=lambda kv: kv[1])
    if vote_region == region and n >= SAVE_RULESET_MIN_SHARE * total:
        cache[key] = ruleset
    return cache[key]


def character_save_ruleset(cur, region, char, faction, cache):
    """save_ruleset() for a save too small to decide (a session upload): the ruleset every other
    deciding save holding this character's blank-realm add-on rows names, if they all agree."""
    key = ("character-save-ruleset", region, char, faction)
    if key not in cache:
        cur.execute("""SELECT DISTINCT source_sha256 FROM marketlens_import.addon_ledger_events
            WHERE edition='forever' AND region=%s AND character=%s AND faction IS NOT DISTINCT FROM %s
              AND coalesce(realm,'')='' AND section LIKE 'WoWCensus:%%' AND source_sha256 IS NOT NULL""",
                    (region, char, faction))
        found = {save_ruleset(cur, sha, region, faction, cache) for (sha,) in cur.fetchall()} - {None}
        cache[key] = found.pop() if len(found) == 1 else None
    return cache[key]


def fill_forever_realms(cur, groups, cache):
    """Name the realm of stored Forever rows recorded with a blank one or with only a ruleset (TSM
    files Forever under "Normal", "PvP", "Roleplay PvP"; some Journalator rows say "PvE"), and the
    faction of rows recorded without one (TSM's realm keys carry no faction there). The event key
    keeps the recorded realm, so later copies of the same rows still dedupe."""
    cur.execute("""SELECT event_key, region, realm, character, faction, section, source_sha256
        FROM marketlens_import.addon_ledger_events
        WHERE edition='forever' AND character IS NOT NULL
          AND (coalesce(realm,'')='' OR lower(trim(realm)) = ANY(%s)
               OR (faction IS NULL AND (section LIKE 'TSM:%%' OR section IN ('Invoices','Posting','Failures'))))""",
                (list(FOREVER_RULESETS),))
    filled = 0
    for key, region, recorded, char, faction, section, sha in cur.fetchall():
        realm = None
        recorded = (recorded or "").strip()
        named = FOREVER_REALM.match(recorded)
        ruleset = named.group(2) if named else FOREVER_RULESETS.get(recorded.lower())
        if named:
            realm = recorded
        elif section.startswith("WoWCensus:") and sha:
            realm = server_realm(cur, source_servers(cur, sha, cache).get(char), cache)
        place = forever_character_realm(cur, char, faction, cache, ruleset)
        if not realm and not place:
            place = ledger_character_realm(cur, region, char, faction, ruleset, cache)
        if not realm and place:
            realm = place[0]
        side = faction if faction in ("Alliance", "Horde") else (place[1] if place else None)
        if not realm and not ruleset and section.startswith("WoWCensus:") and sha:
            realm = (save_ruleset(cur, sha, region, faction, cache)
                     or character_save_ruleset(cur, region, char, faction, cache))
            if realm:
                cur.execute("""UPDATE marketlens_import.addon_ledger_events SET realm=%s WHERE event_key=%s""", (realm, key))
                for name in (None, "", recorded, realm):
                    groups.add(("forever", region, name, char))
                filled += 1
            continue
        if not realm or region_for(cur, "forever", realm, cache) != region:
            continue
        if realm == recorded and side == faction:
            continue
        cur.execute("""UPDATE marketlens_import.addon_ledger_events SET realm=%s, faction=%s, source_game=%s
            WHERE event_key=%s""", (realm, side, source_game_for("forever", realm), key))
        groups.add(("forever", region, None, char))
        groups.add(("forever", region, "", char))
        groups.add(("forever", region, recorded, char))
        groups.add(("forever", region, realm, char))
        filled += 1
    return filled


FOREVER_RULESETS = {"pve": "PvE", "normal": "PvE", "pvp": "PvP", "rp": "RP", "roleplay": "RP",
                    "rp pvp": "RP PvP", "roleplay pvp": "RP PvP", "rppvp": "RP PvP"}


def forever_ruleset_regions(cur, char, realm):
    """TSM names Forever realms by ruleset only ("Roleplay PvP"); the census /who sightings of
    the same character on realms of that ruleset say which region it plays in."""
    ruleset = FOREVER_RULESETS.get(realm.strip().lower())
    if not ruleset:
        return set()
    cur.execute("""SELECT DISTINCT collection_region, realm FROM marketlens_import.characters_with_region
        WHERE source_game='forever' AND name=%s AND collection_region IS NOT NULL""", (char,))
    pattern = re.compile(r"^CAMWOW\s+(?:US|EU|KR|TW)\d+\s+Realm\s+\d+\s+" + re.escape(ruleset) + r"$", re.I)
    return {reg for reg, name in cur.fetchall() if pattern.match(name or "")}


def same_realm_key(edition, a, b):
    """Forever TSM keys name a ruleset ("PvP", "Normal"): two keys match when they mean the same one."""
    a, b = (a or "").strip().lower(), (b or "").strip().lower()
    if edition == "forever" and a in FOREVER_RULESETS and b in FOREVER_RULESETS:
        return FOREVER_RULESETS[a] == FOREVER_RULESETS[b]
    return a == b


def companion_account_region(cur, edition, path, realm, cache):
    """For a character the census hasn't seen yet: the region this companion account's other
    ledger rows on the same realm (Forever: the same ruleset) already resolved to. One account
    plays in one region; None unless every earlier row agrees."""
    manifest = Path(path).with_suffix(".json")
    if not realm or not manifest.exists():
        return None
    try:
        account = json.loads(manifest.read_text(encoding="utf-8")).get("accountId")
    except (OSError, ValueError):
        return None
    if not account:
        return None
    if "accounts" not in cache:
        by = defaultdict(set)
        # <uploads>/addons-<time>/<edition>/<addon>/<receipt>.json
        for m in manifest.parent.parent.parent.parent.glob("addons-*/*/*/*.json"):
            try:
                d = json.loads(m.read_text(encoding="utf-8"))
            except (OSError, ValueError):
                continue
            for h in (d.get("sha256"), d.get("fileSha256")):
                if d.get("accountId") and h:
                    by[d["accountId"]].add(h)
        cache["accounts"] = by
    key = ("account", account, edition, FOREVER_RULESETS.get(realm.strip().lower(), realm.strip().lower()))
    if key not in cache:
        cur.execute("""SELECT DISTINCT realm, region FROM marketlens_import.addon_ledger_events
            WHERE edition=%s AND source_sha256 = ANY(%s)""", (edition, sorted(cache["accounts"].get(account, ()))))
        found = {reg for r, reg in cur.fetchall() if same_realm_key(edition, r, realm)}
        cache[key] = found.pop() if len(found) == 1 else None
    return cache[key]


def account_region(cur, edition, path, rows, cache):
    """Region for realm names that exist in two regions (Illidan, Stormrage): the one every
    unambiguous realm of the same account points to, from the file's own rows and the account's
    WTF realm folders. None unless the vote is unanimous. CJK realms (TW/KR) don't vote: one
    Battle.net account can hold US and TW characters."""
    names = {r.get("realm") for _, r in rows if r.get("realm")}
    parts = Path(path).resolve().parts
    if "Account" in parts and parts[-2:-1] == ("SavedVariables",):
        account_dir = Path(*parts[:-2])
        names |= {d.name for d in account_dir.iterdir() if d.is_dir() and d.name not in ("SavedVariables",)}
    votes = set()
    for name in names:
        if re.search(r"[가-힣一-鿿]", name):
            continue
        reg = region_for(cur, edition, name, cache)
        if reg:
            votes.add(reg)
    return votes.pop() if len(votes) == 1 else None


def source_game_for(edition, realm):
    if edition == "classic-era":
        g = legacy.ERA_SEASON_REALMS.get(realm or "")
        if g:
            return g
    return legacy.SOURCES[edition]


def event_key(edition, region, section, row, occ):
    body = json.dumps(identity(section, row), sort_keys=True, ensure_ascii=False, separators=(",", ":"))
    ident = "|".join(map(str, (edition, region, row.get("realm"), row.get("char"), section, row.get("t"), occ, body)))
    return hashlib.sha256(ident.encode("utf-8")).hexdigest()


def fill_item_ids(cur):
    """Journalator sale rows often carry only the item name: borrow the id from another ledger
    row of the same name and game (a posting, a failure), then from the game's auction scans."""
    cur.execute("""UPDATE marketlens_import.addon_ledger_events e SET item_id = s.item_id
        FROM (SELECT DISTINCT ON (source_game, item_name) source_game, item_name, item_id
              FROM marketlens_import.addon_ledger_events
              WHERE item_id IS NOT NULL AND item_name IS NOT NULL
              ORDER BY source_game, item_name, t DESC) s
        WHERE e.item_id IS NULL AND e.item_name IS NOT NULL
          AND e.source_game = s.source_game AND e.item_name = s.item_name""")
    borrowed = cur.rowcount
    cur.execute("""UPDATE marketlens_import.addon_ledger_events e SET item_id = s.item_id
        FROM (SELECT source_game, name, min(item_id) AS item_id
              FROM marketlens_import.local_auction_snapshots
              WHERE source_game IN (SELECT DISTINCT source_game FROM marketlens_import.addon_ledger_events
                                    WHERE item_id IS NULL AND item_name IS NOT NULL)
              GROUP BY 1, 2 HAVING count(DISTINCT item_id) = 1) s
        WHERE e.item_id IS NULL AND e.item_name IS NOT NULL
          AND e.source_game = s.source_game AND e.item_name = s.name""")
    return borrowed + cur.rowcount


def fill_item_names(cur, table):
    """TSM rows carry only the item id: borrow the name from a ledger row of the same id and game,
    then from the game's newest auction scan of that id."""
    cur.execute(f"""UPDATE marketlens_import.{table} e SET item_name = s.item_name
        FROM (SELECT DISTINCT ON (source_game, item_id) source_game, item_id, item_name
              FROM marketlens_import.addon_ledger_events
              WHERE item_id IS NOT NULL AND coalesce(item_name, '') <> ''
              ORDER BY source_game, item_id, t DESC) s
        WHERE coalesce(e.item_name, '') = '' AND e.item_id IS NOT NULL
          AND e.source_game = s.source_game AND e.item_id = s.item_id""")
    borrowed = cur.rowcount
    cur.execute(f"""UPDATE marketlens_import.{table} e SET item_name = s.name
        FROM (SELECT DISTINCT ON (source_game, item_id) source_game, item_id, name
              FROM marketlens_import.local_auction_snapshots
              WHERE coalesce(name, '') <> ''
                AND source_game IN (SELECT DISTINCT source_game FROM marketlens_import.{table}
                                    WHERE coalesce(item_name, '') = '' AND item_id IS NOT NULL)
              ORDER BY source_game, item_id, captured_at DESC) s
        WHERE coalesce(e.item_name, '') = '' AND e.item_id IS NOT NULL
          AND e.source_game = s.source_game AND e.item_id = s.item_id""")
    return borrowed + cur.rowcount


def pending_sale_time(row, seen):
    """Sale time from a Sale Pending mail: when the gold arrives (realm clock) minus the mail delay."""
    eta_h, eta_m = to_int(row.get("etaHour")), to_int(row.get("etaMin"))
    game_h, game_m = to_int(row.get("gameHour")), to_int(row.get("gameMinute"))
    if None in (eta_h, eta_m, game_h, game_m):
        return None
    ahead = ((eta_h * 60 + eta_m) - (game_h * 60 + game_m)) % 1440
    wait = to_int(row.get("moneyDelay"))
    wait = MAIL_DELAY if wait is None or wait <= 0 else wait * 60 if wait <= 1440 else wait
    return seen - (seen % 60) + ahead * 60 - wait


AUCTION_MAIL_DAYS = 30


def mail_delivered(row, seen):
    """When an auction mail arrived: it is kept AUCTION_MAIL_DAYS days, and daysLeft counts down from that."""
    try:
        days = float(row.get("daysLeft"))
    except (TypeError, ValueError):
        return None
    if not 0 < days <= AUCTION_MAIL_DAYS or days == int(days):
        return None
    delivered = round(seen - (AUCTION_MAIL_DAYS - days) * 86400)
    return delivered if delivered <= seen + 60 else None


def key_row(section, row):
    """The row as keyed: WoWCensus's own rows without their realm. Before its 0.1.16 realm fix the
    add-on could record a Forever realm blank, so one row reaches us with and without it."""
    return {**row, "realm": ""} if section.startswith("WoWCensus:") else row


def rekey_native_rows(cur, groups):
    """Move WoWCensus rows stored under a realm-keyed event key to the realm-free key, or drop them
    when the copy recorded with a blank realm is already stored."""
    cur.execute("""SELECT event_key, edition, region, realm, section, character, row, source_sha256
        FROM marketlens_import.addon_ledger_events
        WHERE section LIKE 'WoWCensus:%%' AND coalesce(row->>'realm', '') <> '' ORDER BY source_sha256, t, event_key""")
    occ, moved, dropped = defaultdict(int), 0, 0
    for key, edition, region, realm, section, char, row, sha in cur.fetchall():
        keyed = key_row(section, row)
        base = (sha, edition, region, char, section, row.get("t"), json.dumps(identity(section, keyed), sort_keys=True))
        occ[base] += 1
        new = event_key(edition, region, section, keyed, occ[base])
        if new == key:
            continue
        cur.execute("DELETE FROM marketlens_import.addon_auction_sales WHERE event_key=%s", (key,))
        cur.execute("SELECT 1 FROM marketlens_import.addon_ledger_events WHERE event_key=%s", (new,))
        if cur.fetchone():
            cur.execute("DELETE FROM marketlens_import.addon_ledger_events WHERE event_key=%s", (key,))
            dropped += 1
        else:
            cur.execute("UPDATE marketlens_import.addon_ledger_events SET event_key=%s WHERE event_key=%s", (new, key))
            moved += 1
        groups.add((edition, region, realm, char))
    return {"moved": moved, "dropped": dropped}


def first_name(char):
    return (char or "").split(" ")[0].lower()


def drop_duplicate_sales(cur):
    """One auction can reach us from WoWCensus's own log and from Journalator or TSM. Forever's
    add-on records only the first name ("Benedict"), Journalator the full one, so they land in
    different groups. A WoWCensus sale with the same realm, item, quantity and total as another
    add-on's sale by the same first name, within 15 minutes, is the same auction: keep the copy
    that knows its listing time, else the other add-on's. A Forever row whose realm stayed a bare
    ruleset ("PvP") pairs with a sale on any realm of that ruleset."""
    cur.execute("""SELECT s.event_key, s.edition, s.region, coalesce(s.realm, ''), coalesce(s.item_id::text, s.item_name),
            s.quantity, s.total, s.sold_at, s.posted_at, s.origin, e.character
        FROM marketlens_import.addon_auction_sales s JOIN marketlens_import.addon_ledger_events e USING (event_key)""")
    pools = defaultdict(list)
    for key, edition, region, realm, item, qty, total, sold, posted, origin, char in cur.fetchall():
        place, bare = realm.strip().lower(), False
        if edition == "forever":
            named = FOREVER_REALM.match(realm.strip())
            if named:
                place = named.group(2).lower()
            elif place in FOREVER_RULESETS:
                place, bare = FOREVER_RULESETS[place].lower(), True
        pools[(edition, region, place, item, qty, total, first_name(char))].append(
            [sold, key, posted, origin, realm.strip().lower(), bare])
    dropped = 0
    for sales in pools.values():
        native = [s for s in sales if s[3] == "wowcensus"]
        others = [s for s in sales if s[3] != "wowcensus"]
        for n in native:
            twin = next((o for o in others if abs(o[0] - n[0]) <= 900
                         and (o[4] == n[4] or o[5] or n[5])), None)
            if not twin:
                continue
            others.remove(twin)
            # The native copy also has the game's own sale messages, so it wins whenever it knows its listing.
            loser = twin if n[2] is not None else n
            cur.execute("DELETE FROM marketlens_import.addon_auction_sales WHERE event_key=%s", (loser[1],))
            dropped += 1
    return dropped


def rebuild_sales(cur, groups):
    """Recompute addon_auction_sales for each (edition, region, realm, character) touched.

    Forever's add-on records a seller by first name ("Naomi") while Journalator and TSM record the
    full name ("Naomi Spellclicker"), so a Forever character is every name with that first word:
    otherwise an invoice never meets the add-on's mail and sale message for the same auction, is
    stored twice and keeps only its "sold by" time (the mail opened, often hours later)."""
    made = 0
    seller = {}
    for edition, region, realm, char in groups:
        if edition == "forever" and char is not None:
            seller[(edition, region, realm, first_name(char))] = "lower(split_part(character, ' ', 1)) = %s"
        else:
            seller.setdefault((edition, region, realm, char), "character IS NOT DISTINCT FROM %s")
    for (edition, region, realm, char), match in seller.items():
        cur.execute(f"""DELETE FROM marketlens_import.addon_auction_sales s USING marketlens_import.addon_ledger_events e
            WHERE s.event_key=e.event_key AND e.edition=%s AND e.region=%s AND e.realm IS NOT DISTINCT FROM %s
              AND {match.replace("character", "e.character")}""", (edition, region, realm, char))
        cur.execute(f"""SELECT event_key, source_game, faction, section, t, item_id, item_name, quantity, money, row
            FROM marketlens_import.addon_ledger_events
            WHERE edition=%s AND region=%s AND realm IS NOT DISTINCT FROM %s AND {match}
              AND (section IN ('Invoices','Posting','TSM:sale','Failures') OR section LIKE 'WoWCensus:%%')
            ORDER BY t, event_key""", (edition, region, realm, char))
        rows = cur.fetchall()
        # Journalator stamps an invoice when the mail is opened, and outside Retail the gold only
        # arrives an hour after the sale, so the invoice time is "sold by", never the sale itself.
        # A sale logged by both add-ons is kept once, as the invoice (it can carry posted_at).
        # TSM files realms under its own key (Forever: the ruleset, "Normal"), so invoices are
        # matched by character across realms. TSM times a sale it saw happen while the seller was
        # online; one it only learned from the mail has the invoice's own time.
        # The pairing runs over the character's rows on every realm key, so each group sees the same pairs.
        live_sale = {}                  # invoice event_key -> TSM's time of the sale
        twins = {}                      # TSM row -> how many of its items no invoice covers
        cur.execute(f"""SELECT event_key, section, item_id, quantity, t, row->>'stack' FROM marketlens_import.addon_ledger_events
            WHERE edition=%s AND region=%s AND {match} AND item_id IS NOT NULL
              AND ((section='Invoices' AND row->>'invoiceType'='seller') OR (section='TSM:sale' AND row->>'source'='Auction'))
            ORDER BY t, event_key""", (edition, region, char))
        both = cur.fetchall()
        invoices = defaultdict(list)    # (item_id, qty) -> [[t, event_key, used]]
        for inv_key, section, item_id, qty, t, _ in both:
            if section == "Invoices":
                invoices[(item_id, qty)].append([t, inv_key, False])
        for key, section, item, qty, t, stack in both:
            if section != "TSM:sale":
                continue
            # One TSM row can hold several auctions of one stack size: quantity 27, stack 9 is three
            # sold stacks. Each auction pairs with its own invoice; the rest stays a TSM sale.
            size = to_int(stack)
            if not (size and qty and size < qty and qty % size == 0):
                size = qty
            matched = []
            for inv in invoices.get((item, size), []):
                if len(matched) == (qty or 0) // (size or 1):
                    break
                if not inv[2] and t - 60 <= inv[0] <= t + 86400:
                    matched.append(inv)
            for inv in matched:
                inv[2] = True
                if inv[0] - t >= LIVE_SALE_GAP:
                    live_sale[inv[1]] = t
            if matched:
                twins[key] = (qty or 0) - len(matched) * (size or 0)
        # name -> [{t, unit, bid, left, whole, auction}]; sale rows may lack an item id.
        # Journalator logs a listing's price per unit and its total count, and one row can be several
        # stacks (220 Runecloth = 11 stacks of 20), so its units are used up a stack at a time.
        # WoWCensus logs one auction with its total buyout: it pairs only with a sale of the whole stack.
        # A listing both add-ons logged is kept once, as Journalator's, with the add-on's auction ids.
        posts = defaultdict(list)
        journalator_posts = []
        for key, sg, fac, section, t, item, name, qty, money, row in rows:
            if section == "Posting" and qty:
                p = dict(t=t, item=item, unit=money, bid=to_int(row.get("bid")), left=qty, whole=False, auctions=set(), n=qty)
                posts[name].append(p)
                journalator_posts.append(p)
            elif section == "WoWCensus:post" and qty and (twin := next((
                    p for p in journalator_posts if not p["auctions"] and p["left"] == qty and p["unit"] is not None
                    and money in (p["unit"], p["unit"] * qty) and abs(p["t"] - t) <= 10 and p in posts[name]), None)):
                twin["auctions"].add(to_int(row.get("auctionID")))
            elif section == "WoWCensus:post" and qty:
                # WoWCensus's own copy of a listing; Journalator only logs Classic listings made through Auctionator.
                bid = to_int(row.get("bid"))
                posts[name].append(dict(t=t, item=item, unit=money / qty if money is not None else None,
                                        bid=bid / qty if bid is not None else None, left=qty, whole=True,
                                        auctions={to_int(row.get("auctionID"))}, n=1))
        # Posting several stacks makes one auction each, but the listing names only the first. The
        # add-on's scan of the player's auctions right after posting lists the rest.
        first_active = {}
        for key, sg, fac, section, t, item, name, qty, money, row in rows:
            auction = to_int(row.get("auctionID")) if section == "WoWCensus:owned" and row.get("status") == "active" else None
            if auction is not None and auction not in first_active:
                first_active[auction] = (t, item, qty, money)
        claimed = {a for stack in posts.values() for p in stack for a in p["auctions"]}
        for auction, (t, item, qty, money) in sorted(first_active.items(), key=lambda a: a[1][0]):
            if auction in claimed or item is None:
                continue
            p = next((p for stack in posts.values() for p in stack if p["item"] == item and p["auctions"]
                      and len(p["auctions"]) < p["n"] and p["t"] <= t <= p["t"] + 30 and p["unit"] is not None
                      and money in (p["unit"], p["unit"] * (qty or 1))), None)
            if p:
                p["auctions"].add(auction)
                claimed.add(auction)
        # The auction house's own list of the player's auctions (modern auction house): the last time an
        # auction was still active and the first time it showed as sold bracket the sale.
        sighted = {}                    # auction id -> [last seen active, first seen sold]
        for key, sg, fac, section, t, item, name, qty, money, row in rows:
            auction = to_int(row.get("auctionID")) if section == "WoWCensus:owned" else None
            if auction is None:
                continue
            seen = sighted.setdefault(auction, [None, None])
            if row.get("status") == "sold":
                seen[1] = t if seen[1] is None else min(seen[1], t)
            elif row.get("status") == "active" and (seen[1] is None or t < seen[1]):
                seen[0] = t if seen[0] is None else max(seen[0], t)
        for stack in posts.values():
            stack.sort(key=lambda p: p["t"])

        def fits(p, qty):
            return p["left"] > 0 and (qty is None or (p["left"] == qty if p["whole"] else p["left"] >= qty))

        def take(p, qty):
            p["left"] = 0 if p["whole"] or qty is None else p["left"] - qty

        # The game's "A buyer has been found" and "has expired" messages name their auction, so that
        # listing is the one that sold or ended; guesses by item name leave such listings alone.
        named = {to_int(row.get("auctionID")) for _, _, _, section, t, _, _, _, _, row in rows
                 if section in ("WoWCensus:sold", "WoWCensus:expired", "WoWCensus:cancelled") and to_int(row.get("auctionID")) is not None}

        def listing_of(name, auction):
            return next((p for p in posts.get(name, []) if auction is not None and auction in p["auctions"] and p["left"] > 0), None)

        def use_listing(name, qty, t, auction=None):
            p = listing_of(name, auction) or next((p for p in posts.get(name, []) if p["t"] <= t and fits(p, qty)
                                                   and not (p["auctions"] and p["auctions"] <= named)), None)
            if p:
                take(p, qty)

        # An expired or cancelled auction used up its listing: the oldest one of that stack. The game's
        # own "has expired" message and Journalator's expired-mail row are the same auction, so a
        # WoWCensus message is only used when Journalator has no failure for that item after it.
        failures = [[t, name, False, qty] for _, _, _, section, t, _, name, qty, _, _ in rows if section == "Failures"]
        ended = []                      # (t, name, qty, auction id) of every listing that ended unsold
        for key, sg, fac, section, t, item, name, qty, money, row in rows:
            if section in ("WoWCensus:expired", "WoWCensus:cancelled"):
                twin = next((f for f in failures if not f[2] and f[1] == name and t - 60 <= f[0] <= t + 30 * 86400), None)
                if twin:
                    twin[2] = True
                auction = to_int(row.get("auctionID"))
                if not twin or auction is not None:
                    # The add-on's message knows which listing ended, so it stands in for Journalator's row.
                    ended.append((t, name, qty, auction))
                else:
                    twin[2] = None
        ended += [(t, name, qty, None) for t, name, used, qty in failures if used is not True]

        # Every completed sale once, each source paired with the others:
        #   Journalator seller invoice (time = gold taken from the mail),
        #   WoWCensus "seller" mail (time = mail first seen; outside Retail the gold comes an hour after the sale),
        #   WoWCensus "seller_temp_invoice" (Sale Pending: arrives at the sale and says when the gold will come),
        #   TSM Auction sale not already covered by an invoice.
        # Forever's auction mail arrives at the sale (its delivery time matches the game's sale message).
        delay = MAIL_DELAY if edition not in ("retail", "forever") else 0
        sales = []
        for key, sg, fac, section, t, item, name, qty, money, row in rows:
            if not qty or money is None or money <= 0:
                continue
            if section == "Invoices" and row.get("invoiceType") == "seller":
                sales.append(dict(key=key, sg=sg, fac=fac, item=item, name=name, qty=qty, money=money, origin="journalator",
                                  taken=t, bound=t - delay, live=live_sale.get(key), mail=None, pending=None))
            elif section == "TSM:sale" and row.get("source") == "Auction" and twins.get(key, qty) > 0:
                left = twins.get(key, qty)
                sales.append(dict(key=key, sg=sg, fac=fac, item=item, name=name, qty=left, money=round(money * left / qty),
                                  origin="tsm", taken=t, bound=t, live=None, mail=None, pending=None))
        native_mail = [r for r in rows if r[3] == "WoWCensus:mail" and r[9].get("invoiceType") in ("seller", "seller_temp_invoice")
                       and r[7] and r[8] and r[8] > 0]
        for key, sg, fac, section, t, item, name, qty, money, row in native_mail:
            if row.get("invoiceType") != "seller":
                continue
            twin = next((x for x in sales if x["origin"] == "journalator" and x["mail"] is None and x["name"] == name
                         and x["qty"] == qty and x["money"] == money and t - 60 <= x["taken"] <= t + 30 * 86400), None)
            delivered = mail_delivered(row, t)
            if twin:
                twin["mail"] = t
                twin["bound"] = min(twin["bound"], t - delay)
                twin["delivered"] = delivered
            else:
                sales.append(dict(key=key, sg=sg, fac=fac, item=item, name=name, qty=qty, money=money, origin="wowcensus",
                                  taken=t, bound=t - delay, live=None, mail=t, pending=None, delivered=delivered))
        for key, sg, fac, section, t, item, name, qty, money, row in native_mail:
            if row.get("invoiceType") != "seller_temp_invoice":
                continue
            twin = next((x for x in sales if x["origin"] in ("journalator", "wowcensus") and x["pending"] is None
                         and x["name"] == name and x["qty"] == qty and x["money"] == money
                         and x["taken"] >= t - 60 and x["taken"] - t <= 30 * 86400), None)
            pending = dict(t=t, eta=pending_sale_time(row, t))
            if twin:
                twin["pending"] = pending
                twin["bound"] = min(twin["bound"], t)
            else:
                sales.append(dict(key=key, sg=sg, fac=fac, item=item, name=name, qty=qty, money=money, origin="wowcensus",
                                  taken=t, bound=t, live=None, mail=None, pending=pending))

        # Prefer the game's buyer-found message. Otherwise use the Sale Pending gold ETA,
        # successful-mail delivery minus the edition's delay, or a corroborated live TSM sale.
        # Collection times and owned-auction snapshots only bound the sale.
        messages = [[t, name, False, to_int(row.get("auctionID"))] for _, _, _, section, t, _, name, _, _, row in rows
                    if section == "WoWCensus:sold"]
        sales.sort(key=lambda x: (x["bound"], x["key"]))
        ended.sort(key=lambda e: e[0])
        for x in sales:
            while ended and ended[0][0] <= x["taken"]:
                t_end, name_end, qty_end, auction_end = ended.pop(0)
                use_listing(name_end, qty_end, t_end, auction_end)
            upper = x["bound"] + 60
            qty, money = x["qty"], x["money"]

            def price_matches(post):
                buyout = post["unit"] * qty if post["unit"] is not None else None
                bid = post["bid"] * qty if post["bid"] is not None else None
                return (buyout is not None and abs(buyout - money) <= 0.5) or (
                    bid is not None and bid <= money + 0.5 and (buyout is None or money <= buyout + 0.5))

            msg = None
            for message in messages:
                t, name, used, auction_id = message
                if used or name != x["name"] or not upper - SALE_WINDOW <= t <= upper:
                    continue
                known = listing_of(name, auction_id)
                if known and (known["t"] > t or not fits(known, qty) or not price_matches(known)):
                    continue
                if known:
                    msg = message
                    break
                if msg is None:
                    msg = message
            # Only a time from one of these is the sale's own; the bound is when the gold was
            # collected, which can be hours or days later, so it gets no time to sell.
            exact = True
            if msg:
                msg[2], sold = True, msg[0]
            elif x["pending"] and x["pending"]["eta"] is not None and x["pending"]["eta"] <= upper:
                sold = x["pending"]["eta"]
            elif x.get("delivered") is not None and x["delivered"] - delay <= upper:
                sold = x["delivered"] - delay
            elif x["live"] is not None:
                sold = x["live"]
            else:
                sold, exact = x["bound"], False
            posted = auction = None
            # Oldest unused posting of the same stack that this sale could have come from:
            # sold at buyout, or won with a bid between the posted bid and buyout. TSM logs no
            # listings, but the seller's Journalator or WoWCensus listing of the stack pairs the same way.
            own = listing_of(x["name"], msg[3]) if msg else None
            latest_post = sold if exact else upper
            for p in ([own] if own else posts.get(x["name"], [])):
                if not fits(p, qty) or p["t"] > latest_post or upper - p["t"] > SALE_WINDOW or (
                        p is not own and p["auctions"] and p["auctions"] <= named):
                    continue
                if price_matches(p):
                    take(p, qty)
                    posted = p["t"]
                    auction = msg[3] if own else next(iter(p["auctions"]), None) if len(p["auctions"]) == 1 else None
                    break
            if posted is not None:
                seen = sighted.get(auction) if auction is not None else None
                if seen and not msg:
                    last_active, first_sold = seen
                    if ((last_active is not None and sold < last_active)
                            or (first_sold is not None and sold > first_sold)):
                        exact = False
                    if first_sold is not None and posted <= first_sold:
                        sold = min(sold, first_sold)
                if sold < posted:
                    posted = None
            cur.execute("""INSERT INTO marketlens_import.addon_auction_sales VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s)""",
                        (x["key"], edition, x["sg"], region, realm, x["fac"], x["item"], x["name"], x["qty"], x["money"],
                         round(x["money"] / x["qty"]), sold, posted, (sold - posted) if posted is not None and exact else None,
                         x["origin"]))
            made += 1
    return made


def rebuild_loot(cur):
    """Recompute addon_loot_sources / addon_loot_items from the whole ledger.

    One source row per loot window (a corpse or world object, keyed by its NPC or object id) and per
    quest turn-in, each with the items it gave. Windows that gave only coin still count: they are the
    kills an item did not drop from."""
    cur.execute("DELETE FROM marketlens_import.addon_loot_sources")
    cur.execute(r"""INSERT INTO marketlens_import.addon_loot_sources
        SELECT event_key, edition, source_game, region, kind, src::bigint, name, t, money FROM (
          SELECT event_key, edition, source_game, region, row->>'type' AS kind,
                 coalesce(row->>'npcID', row->>'objectID') AS src, row->>'name' AS name, t, (CASE WHEN row->>'money' ~ '^-?[0-9]{1,15}$' THEN (row->>'money')::bigint END) AS money
            FROM marketlens_import.addon_ledger_events
           WHERE section='LootContainers' AND row->>'type' IN ('npc','world')
          UNION ALL
          SELECT event_key, edition, source_game, region, 'quest', row->>'questID', row->>'questName', t, (CASE WHEN row->>'rewardMoney' ~ '^-?[0-9]{1,15}$' THEN (row->>'rewardMoney')::bigint END)
            FROM marketlens_import.addon_ledger_events
           WHERE section='Questing' AND row->>'state'='turned in') s
        WHERE src ~ '^[0-9]{1,12}$' AND src::bigint > 0""")
    sources = cur.rowcount
    cur.execute(r"""INSERT INTO marketlens_import.addon_loot_items
        SELECT s.event_key, s.source_game, (it->>'itemID')::int, sum(greatest(coalesce((CASE WHEN it->>'quantity' ~ '^-?[0-9]{1,15}$' THEN (it->>'quantity')::bigint END), 1), 1))
          FROM marketlens_import.addon_loot_sources s
          JOIN marketlens_import.addon_ledger_events e ON e.event_key=s.event_key
          CROSS JOIN LATERAL (SELECT e.row->CASE WHEN s.kind='quest' THEN 'rewardItems' ELSE 'items' END AS x) l
          CROSS JOIN LATERAL (  -- SavedVariables lists arrive as JSON arrays or as {"1": ..., "2": ...}
            SELECT value FROM jsonb_array_elements(CASE WHEN jsonb_typeof(l.x)='array' THEN l.x ELSE '[]'::jsonb END)
            UNION ALL SELECT value FROM jsonb_each(CASE WHEN jsonb_typeof(l.x)='object' THEN l.x ELSE '{}'::jsonb END)) v(it)
         WHERE it->>'itemID' ~ '^[0-9]{1,9}$'
         GROUP BY 1, 2, 3""")
    return sources, cur.rowcount


def find_files(paths):
    out = []
    for p in map(Path, paths):
        if p.is_dir():
            out += sorted(x for x in p.rglob("*.lua") if x.name in ("Journalator.lua", "WoWCensus.lua", "TradeSkillMaster.lua")
                          or x.parent.name in ("journalator", "tsm", "auctionator"))
        else:
            out.append(p)
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("paths", nargs="+")
    ap.add_argument("--region", choices=REGIONS, help="region for every row whose realm region cannot be worked out (the last resort)")
    ap.add_argument("--edition", help="edition when the path can't say (forever, tbc-anniversary, ...)")
    ap.add_argument("--realm-region", action="append", default=[], metavar="REALM=REGION",
                    help="region for a realm name that exists in two regions, e.g. Illidan=us (repeatable)")
    ap.add_argument("--dsn", default=pg.DEFAULT_DSN)
    ap.add_argument("--archive", help="ignored (accepted so tools/import-live.py can run this)")
    ap.add_argument("--dry-run", action="store_true")
    ap.add_argument("--sales-out", help="write the sales this run adds or retimes to this JSON file")
    ap.add_argument("--rebuild-all-sales", action="store_true",
                    help="rebuild addon_auction_sales for every character, not only the ones this run touched")
    args = ap.parse_args()
    if args.edition and args.edition not in EDITIONS:
        raise SystemExit(f"--edition {args.edition!r}: expected one of {sorted(set(EDITIONS.values()))}")
    overrides = {}
    for item in args.realm_region:
        realm, _, reg = item.rpartition("=")
        if not realm or reg not in REGIONS:
            raise SystemExit(f"--realm-region {item!r}: expected REALM=us|eu|kr|tw|cn")
        overrides[realm.strip().lower()] = reg

    conn = pg.psycopg2.connect(args.dsn)
    conn.autocommit = False
    cur = conn.cursor()
    cur.execute("SELECT pg_advisory_lock(hashtext('marketlens-import'))")
    conn.commit()
    schema(cur)
    cur.execute("SELECT sha256 FROM marketlens_import.addon_ledger_sources")
    seen_files = {r[0] for r in cur.fetchall()}

    report, groups, cache = {"files": [], "dryRun": args.dry_run}, set(), {}
    for path in find_files(args.paths):
        data = path.read_bytes()
        digest = hashlib.sha256(data).hexdigest()
        entry = {"file": str(path), "sha256": digest}
        report["files"].append(entry)
        if digest in seen_files:
            entry["result"] = "already imported"
            continue
        seen_files.add(digest)
        kind, edition, region, rows = rows_from_file(path)
        edition = EDITIONS.get(args.edition) if args.edition else edition
        entry.update(kind=kind, edition=edition, rows=len(rows))
        if kind is None:
            entry["result"] = "skipped: not a Journalator or WoWCensus save"
            continue
        if not edition:
            raise SystemExit(f"{path}: edition unknown; pass --edition")
        occ, new, per, problems = defaultdict(int), 0, defaultdict(int), defaultdict(int)
        fallback = region or account_region(cur, edition, path, rows, cache) or args.region
        if not region and fallback:
            entry["ambiguousRealmsRegion"] = fallback
        for section, row in rows:
            t = to_int(row.get("t"))
            if t is None:
                continue
            row["t"] = t
            realm = row.get("realm")
            server = row.pop(SERVER_HINT, None)
            if edition == "forever" and not realm:
                realm = (server_realm(cur, server, cache)
                         or (forever_character_realm(cur, row.get("char"), row.get("faction"), cache) or (realm,))[0])
            reg = (region or overrides.get((realm or "").lower()) or region_for(cur, edition, realm, cache)
                   or character_region(cur, edition, row.get("char"), realm, cache)
                   or companion_account_region(cur, edition, path, realm, cache) or fallback)
            if reg not in REGIONS:
                problems[str(realm)] += 1
                continue
            keyed = key_row(section, row)
            base = (edition, reg, keyed.get("realm") if keyed is not row else realm, row.get("char"), section, t,
                    json.dumps(identity(section, keyed), sort_keys=True))
            occ[base] += 1
            key = event_key(edition, reg, section, keyed, occ[base])
            item, name, qty, money = measures(section, row)
            cur.execute("""INSERT INTO marketlens_import.addon_ledger_events
                (event_key, edition, source_game, region, realm, faction, character, section, t,
                 item_id, item_name, quantity, money, row, source_sha256)
                VALUES (%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s,%s) ON CONFLICT (event_key) DO NOTHING""",
                        (key, edition, source_game_for(edition, realm), reg, realm, row.get("faction"), row.get("char"),
                         section, t, item, name, qty, money, json.dumps(row, ensure_ascii=False), digest))
            if cur.rowcount:
                new += 1
                per[section] += 1
                groups.add((edition, reg, realm, row.get("char")))
        if problems:
            # Kept out rather than guessed, and the file stays unrecorded so a rerun with
            # --region picks those rows up (rows already stored dedupe by event key).
            entry.update(result="partial", newRows=new, skippedRegionUnknown=dict(problems),
                         newBySection=dict(sorted(per.items())))
            seen_files.discard(digest)
            continue
        cur.execute("INSERT INTO marketlens_import.addon_ledger_sources (sha256, kind, path, edition, region, rows, new_rows) VALUES (%s,%s,%s,%s,%s,%s,%s)",
                    (digest, kind, str(path), edition, region or args.region, len(rows), new))
        entry.update(result="imported", newRows=new, newBySection=dict(sorted(per.items())))

    SALE_COLS = "event_key, edition, region, realm, faction, item_id, item_name, quantity, total, unit_price, sold_at, posted_at, seconds_to_sell, origin"
    cur.execute(f"SELECT {SALE_COLS} FROM marketlens_import.addon_auction_sales")
    sales_before = {r[0]: r for r in cur.fetchall()}
    report["itemIdsFilled"] = fill_item_ids(cur)
    report["itemNamesFilled"] = fill_item_names(cur, "addon_ledger_events")
    report["nativeRowsRekeyed"] = rekey_native_rows(cur, groups)
    report["foreverRealmsFilled"] = fill_forever_realms(cur, groups, cache)
    if args.rebuild_all_sales:
        cur.execute("""SELECT DISTINCT edition, region, realm, character FROM marketlens_import.addon_ledger_events
            WHERE section IN ('Invoices','Posting','TSM:sale') OR section LIKE 'WoWCensus:%%'""")
        report["salesRebuilt"] = rebuild_sales(cur, set(cur.fetchall()))
        changed = True
    else:
        report["salesRebuilt"] = rebuild_sales(cur, groups)
        changed = bool(groups)
    report["duplicateSalesDropped"] = drop_duplicate_sales(cur)
    report["saleNamesFilled"] = fill_item_names(cur, "addon_auction_sales")
    changed = changed or bool(report["duplicateSalesDropped"])
    report["lootSources"], report["lootItems"] = rebuild_loot(cur)
    if args.sales_out:
        cur.execute(f"SELECT {SALE_COLS} FROM marketlens_import.addon_auction_sales")
        names = SALE_COLS.split(", ")
        after = {r[0]: r for r in cur.fetchall()}
        changed_sales = [dict(zip(names, r), status="new" if k not in sales_before else "retimed")
                         for k, r in after.items() if sales_before.get(k) != r]
        dropped = [dict(zip(names, r)) for k, r in sales_before.items() if k not in after]
        Path(args.sales_out).write_text(json.dumps({"changed": changed_sales, "removed": dropped}, indent=1,
                                                   ensure_ascii=False), encoding="utf-8")
        report["salesOut"] = {"changed": len(changed_sales), "removed": len(dropped), "file": args.sales_out}
    cur.execute("""SELECT count(*), count(seconds_to_sell) FROM marketlens_import.addon_auction_sales""")
    total, timed = cur.fetchone()
    report["salesTotal"], report["salesWithTimeToSell"] = total, timed
    print(json.dumps(report, indent=1, ensure_ascii=False))
    if args.dry_run:
        conn.rollback()
        print("DRY RUN: rolled back")
        return
    conn.commit()
    print("CHANGED sources=addon-ledger" if changed else "Nothing new")


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        print(f"IMPORT FAILED, nothing was written: {exc}", file=sys.stderr, flush=True)
        raise
