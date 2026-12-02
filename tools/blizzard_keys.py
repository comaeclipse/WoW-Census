#!/usr/bin/env python3
"""Shared Blizzard OAuth credential loading and region-aware round-robin rotation."""
from __future__ import annotations

import base64
import json
import os
import re
import threading
import time
import urllib.parse
import urllib.request
from typing import Callable, Mapping

REGIONS = ("us", "eu", "kr", "tw")
_SUFFIX_ID_RE = re.compile(r"^BLIZZARD_CLIENT_ID_(\d+)$")
_REGION_ID_RE = re.compile(r"^BLIZZARD_CLIENT_ID_(US|EU|KR|TW)(?:_(\d+))?$")


class CredentialSpec:
    def __init__(self, client_id: str, client_secret: str, regions: frozenset[str] | None = None):
        self.client_id = client_id
        self.client_secret = client_secret
        self.regions = regions


def region_from_url(url: str | None) -> str | None:
    if not url:
        return None
    host = (urllib.parse.urlsplit(url).hostname or "").lower()
    if host.endswith(".api.blizzard.com"):
        prefix = host.split(".", 1)[0]
        if prefix in REGIONS:
            return prefix
    return None


def load_credential_specs(environ: Mapping[str, str] | None = None) -> list[CredentialSpec]:
    """Return deduplicated CredentialSpec entries from env vars.

    Global keys (valid for all regions):
      - BLIZZARD_CLIENT_ID + BLIZZARD_CLIENT_SECRET
      - BLIZZARD_CLIENT_ID_<N> + BLIZZARD_CLIENT_SECRET_<N> (ordered by N)
      - BLIZZARD_API_KEYS as comma/semicolon/newline-separated id:secret pairs

    Region-scoped keys (restricted to that region only):
      - BLIZZARD_CLIENT_ID_<REGION> + BLIZZARD_CLIENT_SECRET_<REGION>
      - BLIZZARD_CLIENT_ID_<REGION>_<N> + BLIZZARD_CLIENT_SECRET_<REGION>_<N>
    """
    env = os.environ if environ is None else environ
    specs: list[CredentialSpec] = []
    seen_ids: set[str] = set()

    def add(cid: str | None, secret: str | None, regions: frozenset[str] | None = None) -> None:
        c = (cid or "").strip()
        s = (secret or "").strip()
        if c and s and c not in seen_ids:
            seen_ids.add(c)
            specs.append(CredentialSpec(c, s, regions))

    add(env.get("BLIZZARD_CLIENT_ID"), env.get("BLIZZARD_CLIENT_SECRET"))

    numbered: list[tuple[int, str]] = []
    regional: list[tuple[str, int, str]] = []
    for key in env:
        m = _SUFFIX_ID_RE.match(key)
        if m:
            numbered.append((int(m.group(1)), m.group(1)))
            continue
        rm = _REGION_ID_RE.match(key)
        if rm:
            reg = rm.group(1)
            num = int(rm.group(2)) if rm.group(2) else 0
            regional.append((reg, num, key.removeprefix("BLIZZARD_CLIENT_ID_")))

    for _, suffix in sorted(numbered):
        add(env.get(f"BLIZZARD_CLIENT_ID_{suffix}"), env.get(f"BLIZZARD_CLIENT_SECRET_{suffix}"))

    for reg, _, suffix in sorted(regional):
        add(
            env.get(f"BLIZZARD_CLIENT_ID_{suffix}"),
            env.get(f"BLIZZARD_CLIENT_SECRET_{suffix}"),
            frozenset({reg.lower()}),
        )

    raw_list = (env.get("BLIZZARD_API_KEYS") or "").strip()
    if raw_list:
        for item in re.split(r"[,;\n]+", raw_list):
            entry = item.strip()
            if ":" in entry:
                cid, secret = entry.split(":", 1)
                add(cid, secret)

    if not specs:
        raise SystemExit(
            "Set BLIZZARD_CLIENT_ID and BLIZZARD_CLIENT_SECRET "
            "(or BLIZZARD_CLIENT_ID_2 / BLIZZARD_CLIENT_ID_EU)"
        )
    return specs


def load_credentials(environ: Mapping[str, str] | None = None) -> list[tuple[str, str]]:
    """Backwards-compatible list of (client_id, client_secret) pairs."""
    return [(s.client_id, s.client_secret) for s in load_credential_specs(environ)]


def default_fetch_token(basic: str) -> str:
    req = urllib.request.Request(
        "https://oauth.battle.net/token",
        data=b"grant_type=client_credentials",
        headers={"Authorization": "Basic " + basic},
    )
    with urllib.request.urlopen(req, timeout=25) as response:
        return json.load(response)["access_token"]


class KeySlot:
    """State for one Blizzard OAuth client credential."""

    def __init__(
        self,
        client_id: str,
        client_secret: str,
        regions: frozenset[str] | None = None,
        fetch_token: Callable[[str], str] | None = None,
    ):
        self.client_id = client_id
        self.regions = regions
        self.basic = base64.b64encode(f"{client_id}:{client_secret}".encode()).decode()
        self.token_lock = threading.Lock()
        self.token = ""
        self.next_at = 0.0
        self.cooldown_until = 0.0
        self._fetch_token = fetch_token or default_fetch_token

    def matches(self, region: str | None) -> bool:
        if self.regions is None or region is None:
            return self.regions is None
        return region in self.regions

    def refresh(self, stale: str | None = None) -> str:
        with self.token_lock:
            if stale is not None and self.token != stale:
                return self.token
            self.token = self._fetch_token(self.basic)
            return self.token


class KeyPool:
    """Thread-safe round-robin pool of Blizzard API keys with region scoping, rate limits, and 429 cooldowns."""

    def __init__(
        self,
        rate: float,
        credentials: list[CredentialSpec | tuple[str, str] | tuple[str, str, frozenset[str] | None]] | None = None,
        fetch_token: Callable[[str], str] | None = None,
        lazy_auth: bool = False,
    ):
        raw_specs = credentials if credentials is not None else load_credential_specs()
        specs: list[CredentialSpec] = []
        for item in raw_specs:
            if isinstance(item, CredentialSpec):
                specs.append(item)
            elif len(item) == 2:
                specs.append(CredentialSpec(item[0], item[1], None))
            else:
                specs.append(CredentialSpec(item[0], item[1], item[2]))
        if not specs:
            raise SystemExit("No Blizzard API credentials configured")
        self.gap = 1.0 / max(0.1, rate)
        self.rate_lock = threading.Lock()
        self.cursor = 0
        self.slots = [
            KeySlot(spec.client_id, spec.client_secret, regions=spec.regions, fetch_token=fetch_token)
            for spec in specs
        ]
        if not lazy_auth:
            for slot in self.slots:
                slot.refresh()

    def acquire(self, url: str | None = None, *, region: str | None = None) -> tuple[KeySlot, float]:
        target_region = region.lower() if region else region_from_url(url)
        with self.rate_lock:
            now = time.monotonic()
            n = len(self.slots)
            ordered = [(self.cursor + offset) % n for offset in range(n)]
            candidates = [i for i in ordered if self.slots[i].matches(target_region)]
            if not candidates:
                candidates = [i for i in ordered if self.slots[i].regions is None] or ordered
            best_idx = candidates[0]
            best_due = max(now, self.slots[best_idx].next_at, self.slots[best_idx].cooldown_until)
            for idx in candidates[1:]:
                slot = self.slots[idx]
                due = max(now, slot.next_at, slot.cooldown_until)
                if due < best_due - 1e-9:
                    best_due = due
                    best_idx = idx
            chosen = self.slots[best_idx]
            chosen.next_at = best_due + self.gap
            self.cursor = (best_idx + 1) % n
            return chosen, max(0.0, best_due - now)

    def backoff(self, slot: KeySlot, wait_seconds: float) -> None:
        with self.rate_lock:
            until = time.monotonic() + max(0.0, wait_seconds)
            if until > slot.cooldown_until:
                slot.cooldown_until = until
