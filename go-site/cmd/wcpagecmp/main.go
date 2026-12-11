// Command wcpagecmp fetches each page type from live and from the Go server
// and prints differences that are not cache age.
//
// One live request at a time, at least two seconds apart. Generation stamps
// ("Page generated", a "generated" JSON field) are removed before comparison.
//
//	wcpagecmp -live https://wowcensus.io -go http://127.0.0.1:8080
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

func main() {
	live := flag.String("live", "https://wowcensus.io", "live origin")
	goOrigin := flag.String("go", "", "Go server origin")
	flag.Parse()
	if *goOrigin == "" {
		fmt.Fprintln(os.Stderr, "wcpagecmp: -go is required")
		os.Exit(2)
	}
	paths := flag.Args()
	if len(paths) == 0 {
		paths = []string{
			"/",
			"/classic",
			"/classic/realms",
			"/classic/guilds",
			"/classic/talents",
			"/classic/gear",
			"/classic/classes",
			"/classic/races",
			"/classic/combos",
			"/classic/geography",
			"/classic/professions",
			"/forever",
			"/forever/guilds",
			"/forever/talents",
			"/forever/gear",
			"/forever/classes",
			"/forever/races",
			"/retail",
			"/retail/item/19019",
		}
	}
	client := &http.Client{Timeout: 30 * time.Second}
	var differed int
	for i, path := range paths {
		if i > 0 {
			time.Sleep(2 * time.Second)
		}
		ls, lb, lerr := get(client, strings.TrimRight(*live, "/")+path)
		gs, gb, gerr := get(client, strings.TrimRight(*goOrigin, "/")+path)
		if lerr != nil || gerr != nil {
			differed++
			fmt.Printf("%s\n  live: %v\n  go:   %v\n", path, lerr, gerr)
			continue
		}
		if ls == gs && normalize(lb) == normalize(gb) {
			fmt.Printf("%s  match (%d)\n", path, ls)
			continue
		}
		differed++
		fmt.Printf("%s  live %d (%d bytes)  go %d (%d bytes)\n", path, ls, len(lb), gs, len(gb))
		if line := firstDiff(normalize(lb), normalize(gb)); line != "" {
			fmt.Printf("  %s\n", line)
		}
	}
	if differed > 0 {
		os.Exit(1)
	}
}

func get(client *http.Client, url string) (int, string, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("User-Agent", "wowcensus-pagecmp")
	res, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil {
		return res.StatusCode, "", err
	}
	return res.StatusCode, string(body), nil
}

var (
	rePageGen   = regexp.MustCompile(`Page generated:[^<·\n]*`)
	reJSONGen   = regexp.MustCompile(`"generated"\s*:\s*"[^"]*"`)
	reBust      = regexp.MustCompile(`\?[vt]=\d+`)
	reSpace     = regexp.MustCompile(`[ \t]+`)
	reCFFonts   = regexp.MustCompile(`(?s)<style type="text/css">@font-face.*?</style>`)
	reGFonts    = regexp.MustCompile(`<link rel="preconnect" href="https://fonts\.googleapis\.com">\s*<link href="https://fonts\.googleapis\.com/css2\?[^"]*" rel="stylesheet">`)
	reComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	reBlankLine = regexp.MustCompile(`\n+`)
)

func normalize(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = reCFFonts.ReplaceAllString(s, "<CF_FONTS>")
	s = reGFonts.ReplaceAllString(s, "<CF_FONTS>")
	s = reComment.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "&#039;", "&#39;")
	s = rePageGen.ReplaceAllString(s, "Page generated:")
	s = reJSONGen.ReplaceAllString(s, `"generated":""`)
	s = reBust.ReplaceAllString(s, "")
	s = reSpace.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	out := lines[:0]
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return reBlankLine.ReplaceAllString(strings.Join(out, "\n"), "\n")
}

func firstDiff(a, b string) string {
	al, bl := strings.Split(a, "\n"), strings.Split(b, "\n")
	n := len(al)
	if len(bl) > n {
		n = len(bl)
	}
	for i := 0; i < n; i++ {
		var x, y string
		if i < len(al) {
			x = al[i]
		}
		if i < len(bl) {
			y = bl[i]
		}
		if x == y {
			continue
		}
		return fmt.Sprintf("line %d\n    live: %s\n    go:   %s", i+1, clip(x), clip(y))
	}
	return ""
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 180 {
		return s[:180] + "…"
	}
	return s
}
