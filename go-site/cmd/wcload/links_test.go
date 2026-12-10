package main

import "testing"

func TestExtractLinks(t *testing.T) {
	body := []byte(`<a href="/forever/talents">t</a><a href="#top">x</a><a href="mailto:a@b.c">m</a><a class="c" href="/retail/gear?x=1">g</a>`)
	got := extractLinks(body)
	if len(got) != 2 || got[0] != "/forever/talents" || got[1] != "/retail/gear?x=1" {
		t.Fatalf("%v", got)
	}
}
