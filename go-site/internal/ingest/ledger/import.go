package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/savedlua"
	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
	"wowcensus.io/go-site/internal/worker/feed"
)

const Kind = "addon_ledger_v1"

var private = map[string]bool{"playerName": true, "player": true, "recipient": true, "sender": true, "subject": true, "text": true, "crafterName": true, "crafterNote": true, "customerNote": true, "otherPlayer": true}
var itemRE = regexp.MustCompile(`item:([^|]*)`)
var playerRE = regexp.MustCompile(`Player-\d+-[0-9A-Fa-f]+`)
var tsmRE = regexp.MustCompile(`^r@(.*?)@internalData@csv([A-Za-z]+)$`)
var factionRE = regexp.MustCompile(`^(.*?)\s*-\s*(Alliance|Horde|Neutral)$`)

func obj(v any) map[string]any {
	if m, ok := v.(savedlua.Table); ok {
		return map[string]any(m)
	}
	m, _ := v.(map[string]any)
	return m
}
func keys(m map[string]any) []string {
	a := make([]string, 0, len(m))
	for k := range m {
		a = append(a, k)
	}
	sort.Strings(a)
	return a
}
func values(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	m := obj(v)
	a := []any{}
	ks := keys(m)
	sort.SliceStable(ks, func(i, j int) bool {
		x, e := strconv.Atoi(ks[i])
		y, f := strconv.Atoi(ks[j])
		if e == nil && f == nil {
			return x < y
		}
		return ks[i] < ks[j]
	})
	for _, k := range ks {
		a = append(a, m[k])
	}
	return a
}
func canonical(v any, depth int) (any, error) {
	if depth > 64 {
		return nil, fmt.Errorf("ledger nesting budget")
	}
	if a, ok := v.([]any); ok {
		out := []any{}
		for _, v := range a {
			x, e := canonical(v, depth+1)
			if e != nil {
				return nil, e
			}
			out = append(out, x)
		}
		return out, nil
	}
	m := obj(v)
	if m != nil {
		out := map[string]any{}
		for _, k := range keys(m) {
			x, e := canonical(m[k], depth+1)
			if e != nil {
				return nil, e
			}
			if x == nil {
				continue
			}
			switch a := x.(type) {
			case map[string]any:
				if len(a) == 0 {
					continue
				}
			case []any:
				if len(a) == 0 {
					continue
				}
			}
			out[k] = x
		}
		return out, nil
	}
	switch v := v.(type) {
	case float64:
		if v == math.Trunc(v) {
			return int64(v), nil
		}
	case json.Number:
		if f, e := v.Float64(); e == nil && f == math.Trunc(f) {
			return int64(f), nil
		}
	}
	return v, nil
}
func jsonString(v any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
	s := strings.TrimSuffix(b.String(), "\n")
	s = strings.ReplaceAll(s, `\u2028`, "\u2028")
	return strings.ReplaceAll(s, `\u2029`, "\u2029")
}
func clean(v any, depth int) any {
	if depth > 6 {
		return nil
	}
	if a, ok := v.([]any); ok {
		out := []any{}
		for _, v := range a {
			out = append(out, clean(v, depth+1))
		}
		return out
	}
	if m := obj(v); m != nil {
		out := map[string]any{}
		for _, k := range keys(m) {
			v := m[k]
			if private[k] {
				continue
			}
			if k == "guid" && strings.HasPrefix(source.Text(v), "Player-") {
				continue
			}
			if strings.HasSuffix(k, "Link") {
				if s, ok := v.(string); ok {
					var item any
					var id any
					if match := itemRE.FindStringSubmatch(s); match != nil {
						val := "item:" + strings.TrimRight(playerRE.ReplaceAllString(match[1], ""), ":")
						item = val
						id = number(strings.Split(match[1], ":")[0])
					}
					out[strings.TrimSuffix(k, "Link")+"String"] = item
					out[strings.TrimSuffix(k, "Link")+"ID"] = id
					continue
				}
			}
			out[k] = clean(v, depth+1)
		}
		return out
	}
	return v
}
func number(v any) any {
	if v == nil {
		return nil
	}
	switch v := v.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		i, e := v.Int64()
		if e == nil {
			return i
		}
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v > math.MaxInt64 || v < math.MinInt64 {
			return nil
		}
		return int64(v)
	case string:
		if i, e := strconv.ParseInt(v, 10, 64); e == nil {
			return i
		}
		if f, e := strconv.ParseFloat(v, 64); e == nil {
			return number(f)
		}
	}
	return nil
}
func py(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
func edition(e string) (string, string) {
	switch e {
	case "anniversary", "tbc-anniversary", "classic-progression":
		return "tbc-anniversary", "classic-progression"
	case "classic", "mop-classic":
		return "mop-classic", "mop-classic"
	case "classic_era", "classic-era":
		return "classic-era", "classic"
	case "forever", "classic-beta", "sod", "hardcore", "retail":
		return e, e
	}
	return "", ""
}

type event struct {
	section string
	row     map[string]any
	region  string
}

func journal(raw map[string]any) map[string]any {
	row := obj(clean(raw, 0))
	src := obj(raw["source"])
	delete(row, "source")
	row["char"], row["realm"], row["faction"], row["t"] = src["character"], src["realm"], src["faction"], raw["time"]
	delete(row, "time")
	return row
}
func tsm(v any) []event {
	out := []event{}
	for _, v := range values(v) {
		r := obj(v)
		if source.Text(r["kind"]) == "" {
			continue
		}
		row := map[string]any{}
		for k, v := range r {
			row[k] = v
		}
		if m := factionRE.FindStringSubmatch(source.Text(row["realm"])); m != nil {
			row["realm"] = m[1]
			if _, ok := row["faction"]; !ok {
				row["faction"] = m[2]
			}
		}
		label := "TSM:" + source.Text(row["kind"])
		delete(row, "kind")
		delete(row, "player")
		out = append(out, event{section: label, row: row})
	}
	return out
}
func tsmRaw(db map[string]any) []event {
	out := []any{}
	for _, key := range keys(db) {
		m := tsmRE.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		label := map[string]string{"Sales": "sale", "Buys": "buy", "Expired": "expired", "Cancelled": "cancelled"}[m[2]]
		if label == "" {
			continue
		}
		lines := strings.Split(strings.TrimSpace(source.Text(db[key])), "\n")
		if len(lines) < 2 {
			continue
		}
		header := strings.Split(strings.TrimSuffix(lines[0], "\r"), ",")
		for _, line := range lines[1:] {
			fields := strings.Split(strings.TrimSuffix(line, "\r"), ",")
			raw := map[string]any{}
			for i, k := range header {
				if i < len(fields) {
					raw[k] = fields[i]
				}
			}
			at := number(raw["time"])
			if at == nil {
				continue
			}
			var id any
			if item := source.Text(raw["itemString"]); strings.HasPrefix(item, "i:") {
				id = number(strings.Split(item, ":")[1])
			}
			out = append(out, map[string]any{"kind": label, "realm": m[1], "t": at, "item": raw["itemString"], "itemID": id, "stack": number(raw["stackSize"]), "qty": number(raw["quantity"]), "price": number(raw["price"]), "char": raw["player"], "source": raw["source"]})
		}
	}
	return tsm(out)
}
func native(log map[string]any) []event {
	out := []event{}
	for _, key := range keys(log) {
		entry := obj(log[key])
		for _, v := range values(entry["rows"]) {
			raw := obj(v)
			kind := source.Text(raw["kind"])
			if !strings.Contains(" post sold expired cancelled mail owned ", " "+kind+" ") {
				continue
			}
			row := map[string]any{}
			for k, v := range raw {
				if k != "base" {
					row[k] = v
				}
			}
			row["itemName"] = row["name"]
			delete(row, "name")
			row["char"], row["realm"], row["faction"] = entry["char"], entry["realm"], entry["faction"]
			out = append(out, event{section: "WoWCensus:" + kind, row: row, region: source.Text(obj(entry["identity"])["region"])})
		}
	}
	return out
}
func decode(in staging.Submission) (string, string, []event, error) {
	region := in.Region
	var globals map[string]any
	if strings.HasPrefix(strings.TrimSpace(string(in.Payload)), "{") {
		var body map[string]any
		d := json.NewDecoder(bytes.NewReader(in.Payload))
		d.UseNumber()
		if err := d.Decode(&body); err != nil {
			return "", "", nil, err
		}
		if region == "" {
			region = source.Text(body["region"])
		}
		if _, ok := body["events"]; !ok {
			return "", "", nil, fmt.Errorf("decoded ledger events required")
		}
		out := []event{}
		for _, v := range values(body["events"]) {
			e := obj(v)
			out = append(out, event{section: source.Text(e["section"]), row: obj(e["row"]), region: source.Text(e["region"])})
		}
		return "decoded", region, out, nil
	}
	lua, err := savedlua.Parse(in.Payload)
	if err != nil {
		return "", "", nil, err
	}
	globals = map[string]any(lua)
	if _, ok := globals["WoWCensusDB"]; !ok {
		if old, ok := globals["MarketLensDB"]; ok {
			globals["WoWCensusDB"] = old
		}
	}
	if raw, ok := globals["WoWCensusDB"]; ok {
		db := obj(raw)
		market := obj(db["market"])
		if region == "" {
			region = source.Text(market["region"])
		}
		out := []event{}
		j := obj(market["journalator"])
		for _, section := range keys(j) {
			for _, v := range values(j[section]) {
				out = append(out, event{section: section, row: obj(v)})
			}
		}
		out = append(out, tsm(market["tsm"])...)
		for _, v := range values(market["auctionator"]) {
			r := obj(v)
			if len(r) > 0 {
				r["itemID"] = number(r["key"])
				out = append(out, event{section: "Auctionator:Posting", row: r})
			}
		}
		out = append(out, native(obj(db["auctionLog"]))...)
		return "wowcensus", region, out, nil
	}
	if raw, ok := globals["JournalatorEntries"]; ok {
		out := []event{}
		j := obj(raw)
		for _, section := range keys(j) {
			for _, v := range values(j[section]) {
				out = append(out, event{section: section, row: journal(obj(v))})
			}
		}
		return "journalator", region, out, nil
	}
	if raw, ok := globals["TSMAccounting"]; ok {
		return "tsm", region, tsm(raw), nil
	}
	if raw, ok := globals["TradeSkillMasterDB"]; ok {
		return "tsm", region, tsmRaw(obj(raw)), nil
	}
	if raw, ok := globals["JOURNALATOR_ARCHIVE"]; ok {
		out := []event{}
		stores := obj(obj(obj(raw)["stores"])["SometimesLocked"])
		for _, key := range keys(stores) {
			if !strings.HasPrefix(key, "Logs-") {
				continue
			}
			body, err := decodeBlob(source.Text(obj(stores[key])["data"]))
			if err != nil {
				return "", "", nil, err
			}
			logs := obj(body)
			for _, section := range keys(logs) {
				for _, v := range values(logs[section]) {
					out = append(out, event{section: section, row: journal(obj(v))})
				}
			}
		}
		return "journalator", region, out, nil
	}
	return "", "", nil, fmt.Errorf("unsupported ledger save")
}
func measures(section string, row map[string]any) (any, any, any, any) {
	item, name := number(row["itemID"]), row["itemName"]
	q := row["count"]
	if q == nil {
		q = row["qty"]
	}
	qty := number(q)
	var money any
	field := "money"
	switch section {
	case "Invoices":
		field = "value"
	case "Posting":
		field = "buyout"
	case "Vendoring":
		field = "unitPrice"
	case "Questing":
		field = "rewardMoney"
	case "Trades":
		money = source.Int(number(row["moneyIn"])) - source.Int(number(row["moneyOut"]))
	}
	if strings.HasPrefix(section, "TSM:") || section == "Auctionator:Posting" {
		field = "price"
	}
	if strings.HasPrefix(section, "WoWCensus:") {
		field = "buyout"
		if section == "WoWCensus:mail" {
			field = "bid"
		}
	}
	if money == nil {
		v := row[field]
		if field == "money" && v == nil {
			v = row["value"]
		}
		money = number(v)
	}
	if field == "unitPrice" || field == "price" {
		if money != nil {
			q := source.Int(qty)
			if q == 0 {
				q = 1
			}
			m := source.Int(money)
			if q != 0 && (m > math.MaxInt64/q || m < 0 || q < 0) {
				money = nil
			} else {
				money = m * q
			}
		}
	}
	return item, name, qty, money
}
func Prepare(_ context.Context, in staging.Submission) ([]ingest.Apply, error) {
	kind, region, events, err := decode(in)
	if err != nil {
		return nil, err
	}
	e, sg := edition(in.Edition)
	if e == "" {
		return nil, fmt.Errorf("unknown ledger edition")
	}
	if len(events) > 500000 {
		return nil, fmt.Errorf("ledger event budget")
	}
	digest := staging.Hash(in.Payload)
	type prepared struct {
		event
		key     string
		rowJSON string
		at      int64
	}
	list := []prepared{}
	occ := map[string]int{}
	for _, event := range events {
		row := event.row
		at := number(row["t"])
		if at == nil {
			continue
		}
		row["t"] = at
		if event.section == "" {
			return nil, fmt.Errorf("ledger section missing")
		}
		if event.region == "" {
			event.region = region
		}
		if event.region == "" {
			return nil, fmt.Errorf("ledger requires region provenance")
		}
		if !strings.Contains(" us eu kr tw cn ", " "+event.region+" ") {
			return nil, fmt.Errorf("invalid ledger region")
		}
		keyed := map[string]any{}
		for k, v := range row {
			keyed[k] = v
		}
		if strings.HasPrefix(event.section, "WoWCensus:") {
			keyed["realm"] = ""
		}
		canon, err := canonical(keyed, 0)
		if err != nil {
			return nil, err
		}
		m := obj(canon)
		if event.section == "TrainingCosts" {
			delete(m, "group")
			if t := obj(m["trainer"]); t != nil {
				delete(t, "group")
			}
			canon, err = canonical(m, 0)
			if err != nil {
				return nil, err
			}
		}
		body := jsonString(canon)
		base := strings.Join([]string{e, event.region, py(keyed["realm"]), py(keyed["char"]), event.section, py(at), body}, "|")
		occ[base]++
		ident := strings.Join([]string{e, event.region, py(keyed["realm"]), py(keyed["char"]), event.section, py(at), strconv.Itoa(occ[base]), body}, "|")
		h := sha256.Sum256([]byte(ident))
		list = append(list, prepared{event: event, key: hex.EncodeToString(h[:]), rowJSON: jsonString(row), at: source.Int(at)})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].key < list[j].key })
	plans := []ingest.Apply{}
	for start := 0; start < len(list); start += 100 {
		end := min(start+100, len(list))
		batch := list[start:end]
		plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			var changed int64
			keys := map[string][]string{}
			houses := map[string][]string{}
			for _, p := range batch {
				row := p.row
				sourceGame := sg
				realm := source.Text(row["realm"])
				if e == "classic-era" {
					switch realm {
					case "Wild Growth", "Crusader Strike", "Lone Wolf", "Living Flame":
						sourceGame = "sod"
					case "Doomhowl", "Soulseeker":
						sourceGame = "hardcore"
					}
				}
				item, name, qty, money := measures(p.section, row)
				tag, err := tx.Exec(ctx, `INSERT INTO marketlens_import.addon_ledger_events(event_key,edition,source_game,region,realm,faction,character,section,t,item_id,item_name,quantity,money,row,source_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15) ON CONFLICT DO NOTHING`, p.key, e, sourceGame, p.region, row["realm"], row["faction"], row["char"], p.section, p.at, item, name, qty, money, p.rowJSON, digest)
				if err != nil {
					return 0, err
				}
				if tag.RowsAffected() > 0 {
					changed++
					house := "realm:" + p.region + ":" + sourceGame + ":" + realm + "-" + source.Text(row["faction"])
					if item != nil && source.Int(item) > 0 {
						keys[sourceGame] = append(keys[sourceGame], house+":"+strconv.FormatInt(source.Int(item), 10))
					} else {
						houses[sourceGame] = append(houses[sourceGame], house)
					}
				}
			}
			for edition, keys := range keys {
				if err := feed.Emit(ctx, tx, "auction_item", edition, keys); err != nil {
					return 0, err
				}
			}
			for edition, keys := range houses {
				if err := feed.Emit(ctx, tx, "auction_house", edition, keys); err != nil {
					return 0, err
				}
			}
			return changed, nil
		})
	}
	plans = append(plans, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		_, err := tx.Exec(ctx, `INSERT INTO marketlens_import.addon_ledger_sources(sha256,kind,path,edition,region,rows,new_rows) SELECT $1,$2,$3,$4,$5,$6,count(*) FROM marketlens_import.addon_ledger_events WHERE source_sha256=$1 ON CONFLICT DO NOTHING`, digest, kind, in.Filename, e, region, len(events))
		return 0, err
	})
	return plans, nil
}
