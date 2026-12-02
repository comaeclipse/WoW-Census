import base64
import importlib.util
import io
import os
import pathlib
import unittest
from unittest import mock


def load_mod(name: str, filename: str):
    path = pathlib.Path(__file__).with_name(filename)
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


keys_mod = load_mod("blizzard_keys", "blizzard_keys.py")
guild_mod = load_mod("sync_guild_activity", "sync-guild-activity.py")
char_mod = load_mod("sync_character_armory", "sync-character-armory.py")
forever_mod = load_mod("sync_forever_armory", "sync-forever-armory.py")


class BlizzardKeysTests(unittest.TestCase):
    def test_load_credentials_primary_numbered_and_deduped(self):
        env = {
            "BLIZZARD_CLIENT_ID": "id1",
            "BLIZZARD_CLIENT_SECRET": "sec1",
            "BLIZZARD_CLIENT_ID_2": "id2",
            "BLIZZARD_CLIENT_SECRET_2": "sec2",
            "BLIZZARD_CLIENT_ID_10": "id10",
            "BLIZZARD_CLIENT_SECRET_10": "sec10",
            "BLIZZARD_API_KEYS": "id1:sec1, id3:sec3",
        }
        self.assertEqual(
            keys_mod.load_credentials(env),
            [("id1", "sec1"), ("id2", "sec2"), ("id10", "sec10"), ("id3", "sec3")],
        )

    def test_load_credentials_requires_at_least_one_pair(self):
        with self.assertRaises(SystemExit):
            keys_mod.load_credentials({})

    def test_round_robin_and_429_backoff(self):
        tokens = []

        def fake_fetch(basic: str) -> str:
            tokens.append(basic)
            return "tok-" + basic

        pool = keys_mod.KeyPool(
            100.0,
            credentials=[("id1", "s1"), ("id2", "s2")],
            fetch_token=fake_fetch,
        )
        self.assertEqual(len(tokens), 2)

        s1, _ = pool.acquire()
        s2, _ = pool.acquire()
        s3, _ = pool.acquire()
        self.assertEqual([s1.client_id, s2.client_id, s3.client_id], ["id1", "id2", "id1"])

        # Back off id1; next acquisitions should route exclusively to id2.
        pool.backoff(s1, 60.0)
        picked = [pool.acquire()[0].client_id for _ in range(3)]
        self.assertEqual(picked, ["id2", "id2", "id2"])

    def test_keepalive_blizzard_rotates_and_fails_over_on_429(self):
        env = {
            "BLIZZARD_CLIENT_ID": "id1",
            "BLIZZARD_CLIENT_SECRET": "sec1",
            "BLIZZARD_CLIENT_ID_2": "id2",
            "BLIZZARD_CLIENT_SECRET_2": "sec2",
        }
        b1 = base64.b64encode(b"id1:sec1").decode()
        b2 = base64.b64encode(b"id2:sec2").decode()
        seen_auth = []

        class FakeResp:
            def __init__(self, status, body, headers=None):
                self.status = status
                self._body = body
                self._headers = headers or {}

            def read(self):
                return self._body

            def getheader(self, name):
                return self._headers.get(name)

        class FakeConn:
            def request(self, method, path, body=None, headers=None):
                self._auth = (headers or {}).get("Authorization", "")

            def getresponse(self):
                seen_auth.append(self._auth)
                if self._auth == "Bearer tok-1":
                    return FakeResp(429, b"{}", {"Retry-After": "10"})
                return FakeResp(200, b'{"ok": true}')

        with mock.patch.dict(os.environ, env, clear=True), \
             mock.patch.object(guild_mod.KeepAliveBlizzard, "_fetch_token", side_effect=lambda b: "tok-1" if b == b1 else "tok-2"):
            client = guild_mod.KeepAliveBlizzard(1000.0)
            client._conn = lambda host: FakeConn()
            status, body = client.get("https://us.api.blizzard.com/data/wow/guild/x/roster")
            self.assertEqual(status, 200)
            self.assertEqual(body, {"ok": True})
            self.assertEqual(seen_auth, ["Bearer tok-1", "Bearer tok-2"])

    def test_sync_clients_support_two_keys(self):
        env = {
            "BLIZZARD_CLIENT_ID": "id1",
            "BLIZZARD_CLIENT_SECRET": "sec1",
            "BLIZZARD_CLIENT_ID_2": "id2",
            "BLIZZARD_CLIENT_SECRET_2": "sec2",
        }

        class FakeUrlResp:
            def __init__(self, tok):
                self._buf = io.BytesIO(f'{{"access_token": "{tok}"}}'.encode())

            def read(self, n=-1):
                return self._buf.read(n)

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

        with mock.patch.dict(os.environ, env, clear=True), \
             mock.patch("urllib.request.urlopen", side_effect=[FakeUrlResp("t1"), FakeUrlResp("t2"), FakeUrlResp("t3"), FakeUrlResp("t4")]):
            c1 = char_mod.Blizzard(100.0)
            c2 = forever_mod.Blizzard(100.0)
            self.assertEqual(len(c1.pool.slots), 2)
            self.assertEqual(len(c2.pool.slots), 2)
            self.assertEqual([s.token for s in c1.pool.slots], ["t1", "t2"])
            self.assertEqual([s.token for s in c2.pool.slots], ["t3", "t4"])

    def test_eu_scoped_key_rotates_only_on_eu(self):
        env = {
            "BLIZZARD_CLIENT_ID": "id1",
            "BLIZZARD_CLIENT_SECRET": "sec1",
            "BLIZZARD_CLIENT_ID_2": "id2",
            "BLIZZARD_CLIENT_SECRET_2": "sec2",
            "BLIZZARD_CLIENT_ID_EU": "ideu",
            "BLIZZARD_CLIENT_SECRET_EU": "seceu",
        }
        specs = keys_mod.load_credential_specs(env)
        self.assertEqual([(s.client_id, s.regions) for s in specs], [
            ("id1", None),
            ("id2", None),
            ("ideu", frozenset({"eu"})),
        ])
        pool = keys_mod.KeyPool(1000.0, credentials=specs, fetch_token=lambda b: "t-" + b)
        eu_fresh = [pool.acquire("https://eu.api.blizzard.com/data/wow/guild/x/roster")[0].client_id for _ in range(6)]
        self.assertEqual(eu_fresh, ["id1", "id2", "ideu", "id1", "id2", "ideu"])
        us_picks = [pool.acquire("https://us.api.blizzard.com/data/wow/guild/x/roster")[0].client_id for _ in range(4)]
        self.assertEqual(us_picks, ["id1", "id2", "id1", "id2"])
        self.assertNotIn("ideu", us_picks)
        eu_after = [pool.acquire("https://eu.api.blizzard.com/data/wow/guild/x/roster")[0].client_id for _ in range(6)]
        self.assertEqual(set(eu_after), {"id1", "id2", "ideu"})


if __name__ == "__main__":
    unittest.main()
