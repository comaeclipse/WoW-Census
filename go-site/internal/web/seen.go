package web

import (
	"context"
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
	Unlinked     *int64
	LastDay      int64
	All, D30, D7 seenSpan
	Trend        []int64 // the last 14 days, distinct characters per day
}

func (s *Server) seenActivity(ctx context.Context, source string) (*seenAct, error) {
	sp, cohorts, err := s.store.SeenActivity(ctx, source)
	if err != nil || sp == nil || len(cohorts) == 0 {
		return nil, err
	}
	nw := map[string]map[int64]int64{}
	for _, f := range cohorts {
		if nw[f.Span] == nil {
			nw[f.Span] = map[int64]int64{}
		}
		nw[f.Span][f.Day] = f.N
	}
	if len(nw["all"]) == 0 {
		return nil, nil
	}
	first, last := int64(math.MaxInt64), int64(math.MinInt64)
	for d := range nw["all"] {
		first, last = min(first, d), max(last, d)
	}
	_, hasDay := nw["day"]
	// A quiet day with no first-time sightings still moves the UTC window.
	if sp.Unlinked != nil {
		last = sp.LastDay
	}
	span := func(key string, from, n, p int64) seenSpan {
		out := seenSpan{N: n, Prev: p, FirstDay: from}
		var total int64
		for d := from; d <= last; d++ {
			total += nw[key][d]
			out.Running = append(out.Running, total)
		}
		if hasDay {
			for d := from; d <= last; d++ {
				out.Daily = append(out.Daily, nw["day"][d])
			}
		}
		return out
	}
	a := &seenAct{LastDay: last, Unlinked: sp.Unlinked,
		All: span("all", first, sp.Nall, sp.Pall),
		D30: span("30", max(first, last-29), sp.N30, sp.P30),
		D7:  span("7", max(first, last-6), sp.N7, sp.P7)}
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
