package web

import (
	"html/template"
	"math"
	"strconv"
	"strings"
)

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
