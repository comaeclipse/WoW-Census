package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"strings"
	"time"
)

// Data.php seen_activity() and components/seen.php.

type seenSpan struct {
	N, Prev, FirstDay int64
	Running, Daily    []int64
}

type seenAct struct {
	LastDay      int64
	All, D30, D7 seenSpan
	Trend        []int64 // the last 14 days, distinct characters per day
}

func (s *Server) seenActivity(ctx context.Context, source string) (*seenAct, error) {
	fj, sj, err := s.store.SeenRows(ctx, source)
	if err != nil || fj == "" || sj == "" {
		return nil, err
	}
	var firsts []struct {
		Span  string `json:"span"`
		Dy, N int64
	}
	var spans map[string]any
	if json.Unmarshal([]byte(fj), &firsts) != nil || json.Unmarshal([]byte(sj), &spans) != nil || len(firsts) == 0 || len(spans) == 0 {
		return nil, nil
	}
	nw := map[string]map[int64]int64{}
	for _, f := range firsts {
		if nw[f.Span] == nil {
			nw[f.Span] = map[int64]int64{}
		}
		nw[f.Span][f.Dy] = f.N
	}
	if len(nw["all"]) == 0 {
		return nil, nil
	}
	first, last := int64(math.MaxInt64), int64(math.MinInt64)
	for d := range nw["all"] {
		first, last = min(first, d), max(last, d)
	}
	num := func(k string) int64 {
		if v, ok := spans[k].(float64); ok {
			return int64(v)
		}
		return 0
	}
	day30, _ := spans["day30"].(bool)
	_, hasDay := nw["day"]
	span := func(key string, from int64, n, p string) seenSpan {
		sp := seenSpan{N: num(n), Prev: num(p), FirstDay: from}
		var total int64
		for d := from; d <= last; d++ {
			total += nw[key][d]
			sp.Running = append(sp.Running, total)
		}
		if hasDay && day30 {
			for d := from; d <= last; d++ {
				sp.Daily = append(sp.Daily, nw["day"][d])
			}
		}
		return sp
	}
	a := &seenAct{LastDay: last, All: span("all", first, "nall", "pall"), D30: span("30", max(first, last-29), "n30", "p30"),
		D7: span("7", max(first, last-6), "n7", "p7")}
	if hasDay {
		for d := last - 13; d <= last; d++ {
			a.Trend = append(a.Trend, nw["day"][d])
		}
	}
	return a, nil
}

func seenDay(d int64) string { return time.Unix(d*86400, 0).UTC().Format("Jan 2") }

// seenBox is components/seen.php.
func seenBox(a *seenAct) template.HTML {
	if a == nil {
		return ""
	}
	type rng struct {
		key, label, per string
		len             int64
		r               seenSpan
	}
	ranges := []rng{{"all", "All", "mo", 0, a.All}, {"30", "30", "mo", 30, a.D30}, {"7", "7 days", "wk", 7, a.D7}}
	var b strings.Builder
	b.WriteString("<div class=\"seen\" data-seen>\n<div class=\"hd\"><span>Seen recently</span><span class=\"rng\">")
	for _, r := range ranges {
		fmt.Fprintf(&b, `<button type="button" data-r="%s" aria-pressed="%t">%s</button>`, r.key, r.key == "30", esc(r.label))
	}
	b.WriteString("</span></div>\n")
	for _, r := range ranges {
		delta, down := "", false
		if r.len != 0 && r.r.Prev != 0 && a.All.FirstDay <= a.LastDay-2*r.len+1 {
			pct := 100 * float64(r.r.N-r.r.Prev) / float64(r.r.Prev)
			down = pct < 0
			arrow := "▲ "
			if down {
				arrow = "▼ "
			}
			v := math.Abs(pct)
			num := ""
			if v < 10 {
				num = fmt.Sprintf("%.1f", phpRound(v, 1))
			} else {
				num = trimFloat(phpRound(v, 0))
			}
			delta = arrow + num + "% " + r.per
		}
		vals := r.r.Running
		if r.key != "all" && r.r.Daily != nil {
			vals = r.r.Daily
		}
		pts := sparkPoints(vals)
		line := strings.Join(pts, " ")
		ex, ey, _ := strings.Cut(pts[len(pts)-1], ",")
		var endX float64
		fmt.Sscanf(ex, "%f", &endX)
		hidden := " hidden"
		if r.key == "30" {
			hidden = ""
		}
		fmt.Fprintf(&b, "<div class=\"seen-v\" data-r=\"%s\"%s>\n<div class=\"row\"><span class=\"n\">%s</span><span class=\"lbl\">characters</span>", r.key, hidden, commas(r.r.N))
		if delta != "" {
			cls := "d"
			if down {
				cls = "d dn"
			}
			b.WriteString(`<span class="` + cls + `">` + esc(delta) + `</span>`)
		} else if r.key == "all" {
			b.WriteString(`<span class="d since">since ` + seenDay(a.All.FirstDay) + `</span>`)
		}
		b.WriteString("</div>\n<svg viewBox=\"0 0 208 38\" preserveAspectRatio=\"none\" aria-hidden=\"true\">\n")
		fmt.Fprintf(&b, "<defs><linearGradient id=\"seen-g-%[1]s\" x1=\"0\" y1=\"0\" x2=\"0\" y2=\"1\"><stop offset=\"0\" stop-color=\"#ffd75a\" stop-opacity=\".35\"/><stop offset=\"1\" stop-color=\"#ffd75a\" stop-opacity=\"0\"/></linearGradient></defs>\n", r.key)
		b.WriteString("<line x1=\"0\" y1=\"12.5\" x2=\"208\" y2=\"12.5\" stroke=\"#3a2a10\" stroke-dasharray=\"2 3\"/>\n<line x1=\"0\" y1=\"25.5\" x2=\"208\" y2=\"25.5\" stroke=\"#3a2a10\" stroke-dasharray=\"2 3\"/>\n")
		fmt.Fprintf(&b, "<path d=\"M%s L208,38 L0,38 Z\" fill=\"url(#seen-g-%s)\"/>\n", strings.ReplaceAll(line, " ", " L"), r.key)
		fmt.Fprintf(&b, "<polyline points=\"%s\" fill=\"none\" stroke=\"#ffd75a\" stroke-width=\"1.5\" stroke-linejoin=\"round\" vector-effect=\"non-scaling-stroke\"/>\n", line)
		fmt.Fprintf(&b, "<circle cx=\"%s\" cy=\"%s\" r=\"2.2\" fill=\"#fff3c0\" stroke=\"#ffd75a\"/>\n</svg>\n", trimFloat(endX-2), ey)
		fmt.Fprintf(&b, "<div class=\"ax\"><span>%s</span><span>%s</span><span>%s</span></div>\n</div>\n", seenDay(r.r.FirstDay),
			seenDay((r.r.FirstDay+a.LastDay)/2), seenDay(a.LastDay))
	}
	b.WriteString("</div>\n<script>document.querySelectorAll('[data-seen]').forEach(function(box){box.querySelectorAll('.rng button').forEach(function(b){b.onclick=function(){box.querySelectorAll('.rng button').forEach(function(o){o.setAttribute('aria-pressed',String(o===b))});box.querySelectorAll('.seen-v').forEach(function(v){v.hidden=v.dataset.r!==b.dataset.r})}})})</script>")
	return template.HTML(b.String())
}
