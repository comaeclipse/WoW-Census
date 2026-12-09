import importlib.util
import pathlib
import unittest
from unittest.mock import Mock,patch

PATH = pathlib.Path(__file__).with_name("sync-guild-activity.py")
SPEC = importlib.util.spec_from_file_location("sync_guild_activity", PATH)
mod = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(mod)


class SyncGuildActivityTests(unittest.TestCase):
    def test_oauth_retries_temporary_gateway_error(self):
        bad=Mock();bad.getresponse.return_value.status=502;bad.getresponse.return_value.read.return_value=b'{}'
        bad.getresponse.return_value.getheader.return_value=None
        good=Mock();good.getresponse.return_value.status=200;good.getresponse.return_value.read.return_value=b'{"access_token":"test-token"}'
        with patch.object(mod.http.client,'HTTPSConnection',side_effect=[bad,good]),patch.object(mod.time,'sleep'):
            self.assertEqual(mod.KeepAliveBlizzard._fetch_token('test-basic'),'test-token')
        bad.close.assert_called_once();good.close.assert_called_once()

    def test_oauth_invalid_credentials_fail_without_retry(self):
        bad=Mock();bad.getresponse.return_value.status=400;bad.getresponse.return_value.read.return_value=b'{}'
        with patch.object(mod.http.client,'HTTPSConnection',return_value=bad) as connect,patch.object(mod.time,'sleep') as sleep:
            with self.assertRaisesRegex(RuntimeError,'HTTP 400'):mod.KeepAliveBlizzard._fetch_token('test-basic')
            self.assertEqual(connect.call_count,1);sleep.assert_not_called()

    def test_oauth_outage_returns_temporary_failure_after_retries(self):
        bad=Mock();bad.getresponse.return_value.status=502;bad.getresponse.return_value.read.return_value=b'{}'
        bad.getresponse.return_value.getheader.return_value=None
        with patch.object(mod.http.client,'HTTPSConnection',return_value=bad),patch.object(mod.time,'sleep'):
            with self.assertRaises(mod.OAuthTemporaryError):mod.KeepAliveBlizzard._fetch_token('test-basic')

    def test_parse_guild_url_all_editions(self):
        self.assertEqual(
            mod.parse_guild_url("https://forever.raiderio.com/guilds/us/pvp/BL"),
            ("forever", "us", "", "BL"),
        )
        self.assertEqual(
            mod.parse_guild_url("https://forever.raiderio.com/guilds/kr/pvp/%ED%98%B8%EB%93%9C"),
            ("forever", "kr", "", "호드"),
        )
        self.assertEqual(
            mod.parse_guild_url("https://raider.io/guilds/us/stormrage/The%20Old%20Gods"),
            ("retail", "us", "stormrage", "The Old Gods"),
        )
        self.assertEqual(
            mod.parse_guild_url("https://tbc.raider.io/guilds/us/dreamscythe/Soul%20Reapers"),
            ("classic-progression", "us", "dreamscythe", "Soul Reapers"),
        )

    def test_urls_across_editions(self):
        self.assertEqual(
            mod.guild_roster_url("forever", "us", "", "bl"),
            "https://us.api.blizzard.com/data/wow/guild/bl/roster?namespace=profile-forever-us&locale=en_US",
        )
        self.assertEqual(
            mod.guild_roster_url("retail", "eu", "kazzak", "echo"),
            "https://eu.api.blizzard.com/data/wow/guild/kazzak/echo/roster?namespace=profile-eu&locale=en_US",
        )
        self.assertEqual(
            mod.character_profile_url("mop-classic", "us", "pagle", "grok"),
            "https://us.api.blizzard.com/profile/wow/character/pagle/grok?namespace=profile-classic-us&locale=en_US",
        )
        self.assertEqual(
            mod.character_profile_url("classic-progression", "us", "dreamscythe", "kraize"),
            "https://us.api.blizzard.com/profile/wow/character/dreamscythe/kraize?namespace=profile-classicann-us&locale=en_US",
        )
        for src in ("classic", "sod", "hardcore"):
            self.assertIn("namespace=profile-classic1x-us", mod.character_profile_url(src, "us", "whitemane", "test"))

    def test_public_id_parity(self):
        # Must match sync-character-armory.py and sync-forever-armory.py SQL hashes.
        sync_std_path = pathlib.Path(__file__).with_name("sync-character-armory.py")
        spec = importlib.util.spec_from_file_location("std", sync_std_path)
        std = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(std)
        self.assertEqual(
            mod.standard_public_id("retail", "us", "Stormrage", "Example"),
            std.public_id("retail", "us", "Stormrage", "Example"),
        )
        self.assertRegex(mod.forever_public_id("us", "Vapor Izor"), r"^\d{12}$")

    def test_slugify_request_preserves_sharp_s(self):
        self.assertEqual(mod.slugify_request("Weißwurst"), "weißwurst")
        self.assertEqual(mod.slugify_request("Mal'Ganis"), "malganis")


if __name__ == "__main__":
    unittest.main()
