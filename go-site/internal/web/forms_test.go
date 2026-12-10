package web

import "testing"

func TestShoutCensor(t *testing.T) {
	for in, want := range map[string]string{
		"hello world":        "hello world",
		"Niger is a country": "Niger is a country",
		"you fag":            "you ***",
		"fag fag":            "*** ***",
		"f.a.g":              "*****",
		"f a g g o t":        "***********",
		"fags!":              "****!",
		"faggots":            "*******",
		"n1gg3r":             "******",
		"heil hitler":        "***********",
		"snag":               "snag",
		"r e t a r d ok":     "*********** ok",
		"1488":               "****",
		"14880":              "14880",
	} {
		got, _ := shoutCensor(in)
		if got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}
