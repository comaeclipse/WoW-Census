// Package source supplies guarded writes for authoritative source rows only.
package source

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"sort"
	"strconv"
	"strings"
	"time"
	"wowcensus.io/go-site/internal/ingest/staging"
)

func Object(b []byte) (map[string]any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v map[string]any
	err := d.Decode(&v)
	if v == nil && err == nil {
		err = fmt.Errorf("source document must be an object")
	}
	return v, err
}
func Text(v any) string { s, _ := v.(string); return s }
func Int(v any) int64 {
	switch n := v.(type) {
	case json.Number:
		i, _ := n.Int64()
		return i
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}
func Map(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}
func Array(v any) []any { a, _ := v.([]any); return a }
func JSON(v any) string { b, _ := json.Marshal(v); return string(b) }
func Hash(v any) string { return staging.Hash([]byte(JSON(v))) }
func Login(v any) any {
	if n := Int(v); n > 0 {
		return time.UnixMilli(n).UTC()
	}
	return nil
}

// guard is trusted adapter SQL; identifiers and column ordering come only from
// native code. Every update compares its final row before writing anything.
func Upsert(ctx context.Context, tx pgx.Tx, table string, keys []string, row map[string]any, guard string) (int64, error) {
	cols := make([]string, 0, len(row))
	for k := range row {
		cols = append(cols, k)
	}
	sort.Strings(cols)
	keyset := map[string]bool{}
	var conflict []string
	for _, k := range keys {
		keyset[k] = true
		conflict = append(conflict, pgx.Identifier{k}.Sanitize())
	}
	var quoted, args, updates, left, right []string
	var values []any
	for i, col := range cols {
		q := pgx.Identifier{col}.Sanitize()
		quoted = append(quoted, q)
		args = append(args, "$"+strconv.Itoa(i+1))
		value := row[col]
		if number, ok := value.(json.Number); ok {
			if n, err := number.Int64(); err == nil {
				value = n
			} else {
				f, err := number.Float64()
				if err != nil {
					return 0, err
				}
				value = f
			}
		}
		values = append(values, value)
		if !keyset[col] {
			updates = append(updates, q+"=excluded."+q)
			left = append(left, pgx.Identifier{table, col}.Sanitize())
			right = append(right, "excluded."+q)
		}
	}
	sql := "INSERT INTO " + pgx.Identifier{"marketlens_import", table}.Sanitize() + "(" + strings.Join(quoted, ",") + ") VALUES(" + strings.Join(args, ",") + ") ON CONFLICT(" + strings.Join(conflict, ",") + ") DO "
	if len(updates) == 0 {
		sql += "NOTHING"
	} else {
		sql += "UPDATE SET " + strings.Join(updates, ",") + " WHERE ROW(" + strings.Join(left, ",") + ") IS DISTINCT FROM ROW(" + strings.Join(right, ",") + ")"
		if guard != "" {
			sql += " AND (" + guard + ")"
		}
	}
	tag, err := tx.Exec(ctx, sql, values...)
	return tag.RowsAffected(), err
}
