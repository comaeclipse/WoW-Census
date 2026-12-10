package web

import (
	"fmt"
	"html/template"
	"math"
	"net/url"
	"strconv"
	"strings"

	"wowcensus.io/go-site/internal/store"
)

// classColors are common.js CLASS_COLOR, keyed by class name.
var classColors = map[string]string{
	"Druid": "#FF7D0A", "Hunter": "#ABD473", "Mage": "#69CCF0", "Paladin": "#F58CBA", "Priest": "#FFFFFF",
	"Rogue": "#FFF569", "Shaman": "#0070DE", "Warlock": "#9482C9", "Warrior": "#C79C6E",
	"Death Knight": "#C41E3A", "Monk": "#00FF98", "Demon Hunter": "#A330C9", "Evoker": "#33937F",
}

var funcs = template.FuncMap{
	"commas":        commas,
	"num":           func(n int) string { return commas(int64(n)) },
	"asset":         asset,
	"adsenseTag":    func() template.HTML { return adsenseTag },
	"edURL":         edURL,
	"edLinks":       editionLinks,
	"crumb":         crumbHTML,
	"banner":        bannerHTML,
	"section":       sectionOpen,
	"endSection":    sectionClose,
	"notice":        noticeHTML,
	"html":          func(s string) template.HTML { return template.HTML(s) },
	"phpEsc":        phpEsc,
	"inc":           func(i int) int { return i + 1 },
	"supportRaised": func() int { return supportRaised },
	"supportGoal":   func() int { return supportGoal },
	"fundShare": func() float64 {
		return math.Round(math.Max(0, math.Min(1, float64(supportRaised)/supportGoal))*10000) / 10000
	},
	"fundPct": func() int { return int(math.Round(math.Max(0, math.Min(100, 100*float64(supportRaised)/supportGoal)))) },
	"siteLinks": func() [][2]string {
		return [][2]string{{"Home", "/"}, {"Blog", "/blog.php"}, {"FAQ", "/faq.php"}, {"Shoutbox", "/shoutbox/"}, {"Contact", "/contact"}}
	},
	"stat": func(label, value, note string) template.HTML { return statHTML(label, value, note, false, "", "") },
	"statStyle": func(label, value, note, style string) template.HTML {
		return statHTML(label, value, note, false, "", style)
	},
	"statV":  func(label, value string) template.HTML { return statHTML(label, value, "", true, "", "") },
	"statID": func(label, id string) template.HTML { return statHTML(label, "", "", true, id, "") },
	"dict": func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	},
}

func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

func dur(sec float64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%.0fs", sec)
	case sec < 3600:
		return fmt.Sprintf("%.0fm", sec/60)
	case sec < 86400:
		return fmt.Sprintf("%.1fh", sec/3600)
	}
	return fmt.Sprintf("%.1fd", sec/86400)
}

// soldWithin is the "time to sell" cell: exact when known, an upper bound when only the listing is known.
func soldWithin(s store.Sale) string {
	if s.SecondsToSell != nil {
		return dur(float64(*s.SecondsToSell))
	}
	if s.PostedAt != nil {
		return "≤ " + dur(s.SoldAt.Sub(*s.PostedAt).Seconds())
	}
	return "—"
}

func guildURL(dir, region, realm, name string) string {
	if region == "" {
		region = "-"
	}
	if realm == "" {
		realm = "-"
	}
	return "/" + dir + "/guild/" + url.PathEscape(region) + "/" + url.PathEscape(realm) + "/" + url.PathEscape(name) + "/"
}

// houseLabel turns realm:us:forever:CAMWOW US1 Realm 2 PvP-Alliance into "US · CAMWOW US1 Realm 2 PvP · Alliance".
func houseLabel(game string) string {
	parts := strings.Split(game, ":")
	name := parts[len(parts)-1]
	region := ""
	if len(parts) >= 4 {
		region = strings.ToUpper(parts[1]) + " · "
	}
	if i := strings.LastIndex(name, "-"); i > 0 && (name[i+1:] == "Alliance" || name[i+1:] == "Horde") {
		name = name[:i] + " · " + name[i+1:]
	}
	return region + name
}
