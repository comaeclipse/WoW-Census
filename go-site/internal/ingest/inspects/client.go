package inspects

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"wowcensus.io/go-site/internal/ingest"
	"wowcensus.io/go-site/internal/ingest/savedlua"

	"wowcensus.io/go-site/internal/ingest/source"
	"wowcensus.io/go-site/internal/ingest/staging"
)

// PrepareClient routes a complete install save without dropping retained beta,
// live or Hardcore observations. JSON exports already name their source edition.
func PrepareClient(ctx context.Context, in staging.Submission) ([]ingest.Apply, error) {
	if strings.HasPrefix(strings.TrimSpace(string(in.Payload)), "{") {
		return Prepare(ctx, in)
	}
	globals, err := savedlua.Parse(in.Payload)
	if err != nil {
		return nil, err
	}
	if _, ok := globals["NameplateInspectDB"]; !ok {
		return nil, fmt.Errorf("NameplateInspectDB required")
	}
	db := object(globals["NameplateInspectDB"])
	groups := map[string][]any{}
	for _, guid := range sortedKeys(db) {
		if !strings.HasPrefix(guid, "Player-") {
			continue
		}
		raw := object(db[guid])
		raw["guid"] = guid
		flavor := source.Text(raw["flavor"])
		edition := map[string]string{"classic-era": "classic", "tbc-anniversary": "classic-progression"}[flavor]
		if edition == "" {
			edition = flavor
		}
		if edition == "" {
			edition = "classic-beta"
		}
		if flavor == "classic-era" {
			realm := source.Text(raw["realm"])
			if realm == "" {
				realm = source.Text(raw["observerRealm"])
			}
			if strings.EqualFold(realm, "Doomhowl") || strings.HasPrefix(strings.ToLower(realm), "doomhowl-") {
				edition = "hardcore"
			}
		}
		if in.Edition == "forever" && edition == "classic-beta" && source.Int(raw["time"]) >= 1793833200 {
			edition = "forever"
		}
		switch in.Edition {
		case "forever":
			if edition != "forever" && edition != "classic-beta" {
				continue
			}
		case "classic_era":
			if edition != "classic" && edition != "sod" && edition != "hardcore" {
				continue
			}
		case "classic":
			if edition != "mop-classic" {
				continue
			}
		case "anniversary":
			if edition != "classic-progression" {
				continue
			}
		default:
			if edition != in.Edition {
				continue
			}
		}
		// Same source shape as export-local-inspects.mjs: lists/groups become arrays.
		nodes := []any{}
		for _, v := range list(raw["list"]) {
			node := object(v)
			node["groups"] = list(node["groups"])
			nodes = append(nodes, node)
		}
		raw["list"] = nodes
		groups[edition] = append(groups[edition], raw)
	}
	keys := sortedKeysAny(groups)
	var plans []ingest.Apply
	for _, edition := range keys {
		payload, err := json.Marshal(map[string]any{"source": edition, "region": in.Region, "records": groups[edition]})
		if err != nil {
			return nil, err
		}
		child := in
		child.Edition = edition
		child.Payload = payload
		plan, err := Prepare(ctx, child)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan...)
	}
	return plans, nil
}

func sortedKeys(m map[string]any) []string {
	a := make([]string, 0, len(m))
	for k := range m {
		a = append(a, k)
	}
	sort.Strings(a)
	return a
}
func sortedKeysAny(m map[string][]any) []string {
	a := make([]string, 0, len(m))
	for k := range m {
		a = append(a, k)
	}
	sort.Strings(a)
	return a
}
