package blizzard

import (
	"net/url"
	"testing"
)

func TestBridgeable(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://us.api.blizzard.com/profile/wow/character/stormrage/bob?namespace=profile-us":            true,
		"https://eu.api.blizzard.com/profile/wow/character/x/y/equipment?namespace=profile-classicann-eu": true,
		"https://us.api.blizzard.com/data/wow/realm/index?namespace=dynamic-us":                           false,
		"https://us.api.blizzard.com/data/wow/guild/stormrage/foo/roster?namespace=profile-us":            false,
		"https://us.api.blizzard.com/data/wow/connected-realm/1/auctions?namespace=dynamic-classic-us":    false,
	} {
		u, _ := url.Parse(raw)
		if got := bridgeable(u); got != want {
			t.Errorf("%s: got %v want %v", raw, got, want)
		}
	}
}
