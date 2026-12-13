package store

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"wowcensus.io/go-site/db"
	"wowcensus.io/go-site/internal/testkit"
)

func publishItemNames(t *testing.T, d *testkit.DB) {
	t.Helper()
	ctx := context.Background()
	if _, err := d.Pool.Exec(ctx, `UPDATE wc.item_name_bootstrap SET done_at = coalesce(done_at, now()) WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.Pool.QueryRow(ctx, `SELECT wc.item_name_mark_ready(20)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, `SELECT wc.item_name_publish()`); err != nil {
		t.Fatal(err)
	}
}

func TestItemNameDictionary(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	ins := func(game string, id, at int64, name, crafter, category string) {
		t.Helper()
		var cr, cat any
		if crafter != "" {
			cr = crafter
		}
		if category != "" {
			cat = category
		}
		d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
			(source_game, game, item_id, captured_at, name, category, item_source, crafter, source_sha256)
			VALUES ('retail', $1, $2, $3, $4, $5, 'scan', $6, $7)`,
			game, id, at, name, cat, cr, fmt.Sprintf("sha-%s-%d-%d", game, id, at))
	}
	ins("b-game", 7, 5000, "Newer From Later Game", "", "")
	ins("a-game", 7, 1000, "Earlier Game Wins", "Smith", "Sword")
	ins("a-game", 7, 1500, "Earlier Game Newest", "", "Sword")
	ins("a-game", 8, 1000, "item:8", "", "")
	ins("a-game", 9, 1000, "", "", "")
	ins("m-game", 10, 1000, "Mace", "", "")
	ins("m-game", 10, 1100, "Mace", "", "")
	ins("z-game", 11, 9000, "Zed", "", "")
	ins("a-game", 11, 1000, "Aye", "", "")

	st, err := Open(ctx, d.URL, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	before, err := st.LatestScanName(ctx, "retail", 7)
	if err != nil || before != "Newer From Later Game" {
		t.Fatalf("unpublished name %q %v; publication must keep the newest-snapshot rule", before, err)
	}
	publishItemNames(t, d)
	got, err := st.SavedItemNames(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	wantSnap, err := st.savedItemNamesFromSnapshots(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(wantSnap) {
		t.Fatalf("dictionary %d names, snapshots %d: dict %v snap %v", len(got), len(wantSnap), got, wantSnap)
	}
	for id, name := range wantSnap {
		if got[id] != name {
			t.Errorf("item %d dictionary %q snapshot precedence %q", id, got[id], name)
		}
	}
	if got[7] != "Earlier Game Newest" || got[8] != "" || got[9] != "" || got[11] != "Aye" {
		t.Fatalf("precedence %+v", got)
	}
	if _, ok := got[8]; ok {
		t.Fatal("placeholder item:8 was stored")
	}
	name, err := st.LatestScanName(ctx, "retail", 7)
	if err != nil || name != "Earlier Game Newest" {
		t.Fatalf("latest %q %v", name, err)
	}
	if name, err = st.LatestScanName(ctx, "retail", 8); err != nil || name != "" {
		t.Fatalf("unknown name %q %v", name, err)
	}
	id, crafter, ok, err := st.RecipeTaught(ctx, "retail", "Earlier Game Newest")
	if err != nil || !ok || id != 7 || crafter != "" {
		t.Fatalf("recipe %d %q ok=%v %v", id, crafter, ok, err)
	}

	var at int64
	var stored string
	if err := d.Pool.QueryRow(ctx, `SELECT captured_at, name FROM wc_serve.item_name WHERE item_id=10`).Scan(&at, &stored); err != nil || at != 1100 || stored != "Mace" {
		t.Fatalf("newer same-name observation stored %q at %d (%v)", stored, at, err)
	}
	ins("m-game", 10, 1050, "Older Correction", "", "")
	if err := d.Pool.QueryRow(ctx, `SELECT captured_at, name FROM wc_serve.item_name WHERE item_id=10`).Scan(&at, &stored); err != nil || at != 1100 || stored != "Mace" {
		t.Fatalf("older correction replaced a newer observation: %q at %d (%v)", stored, at, err)
	}
	ins("m-game", 10, 1000+21600, "Mace", "", "")
	if err := d.Pool.QueryRow(ctx, `SELECT captured_at FROM wc_serve.item_name WHERE item_id=10`).Scan(&at); err != nil || at != 1000+21600 {
		t.Fatalf("newer capture was not stored immediately: %d (%v)", at, err)
	}

	d.Exec(t, `DELETE FROM marketlens_import.local_auction_snapshots WHERE item_id=11`)
	if name, err = st.LatestScanName(ctx, "retail", 11); err != nil || name != "Aye" {
		t.Fatalf("retention dropped name %q %v", name, err)
	}

	plan := explain(t, d, `EXPLAIN SELECT item_id, name FROM wc_serve.item_name WHERE source_game='retail' AND locale='en_US'`)
	if strings.Contains(plan, "Sort") || strings.Contains(plan, "local_auction_snapshots") {
		t.Fatalf("name read is not an indexed dictionary lookup:\n%s", plan)
	}

	d.Exec(t, `DELETE FROM wc_serve.item_name`)
	d.Exec(t, `UPDATE wc.item_name_bootstrap SET next_page=0, end_page=NULL, done_at=NULL`)
	for {
		var n int
		if err := d.Pool.QueryRow(ctx, `SELECT wc.item_name_bootstrap_step(1)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	again, err := st.SavedItemNames(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	if again[7] != "Earlier Game Newest" || again[11] != "" || again[10] != "Mace" {
		t.Fatalf("bootstrap %+v", again)
	}
	var done bool
	if err := d.Pool.QueryRow(ctx, `SELECT done_at IS NOT NULL FROM wc.item_name_bootstrap WHERE id=1`).Scan(&done); err != nil || !done {
		t.Fatalf("bootstrap not finished (%v)", err)
	}
	var second int
	if err := d.Pool.QueryRow(ctx, `SELECT wc.item_name_bootstrap_step(8)`).Scan(&second); err != nil || second != 0 {
		t.Fatalf("finished bootstrap did more work: %d %v", second, err)
	}
	var ver int
	if err := d.Pool.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	t.Logf("server_version_num=%d", ver)
}

func TestItemNameRetentionKeepsWinner(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
		(source_game, game, item_id, captured_at, name, source_sha256)
		VALUES ('retail', 'a', 1, 10, 'Kept', 'sha-keep')`)
	st, err := Open(ctx, d.URL, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if name, err := st.LatestScanName(ctx, "retail", 1); err != nil || name != "Kept" {
		t.Fatalf("unpublished name %q %v", name, err)
	}
	d.Exec(t, `DELETE FROM marketlens_import.local_auction_snapshots WHERE item_id=1`)
	if name, err := st.LatestScanName(ctx, "retail", 1); err != nil || name != "" {
		t.Fatalf("unpublished path kept a deleted snapshot name %q %v", name, err)
	}
	publishItemNames(t, d)
	gone, err := st.savedItemNamesFromSnapshots(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := gone[1]; ok {
		t.Fatal("snapshot re-read still found a deleted name")
	}
	name, err := st.LatestScanName(ctx, "retail", 1)
	if err != nil || name != "Kept" {
		t.Fatalf("dictionary lost the retained name %q %v", name, err)
	}
	if unknown, err := st.LatestScanName(ctx, "retail", 99); err != nil || unknown != "" {
		t.Fatalf("unknown item returned %q %v", unknown, err)
	}
	if _, err := d.Pool.Exec(ctx, `SELECT wc.item_name_unpublish()`); err != nil {
		t.Fatal(err)
	}
	if name, err = st.LatestScanName(ctx, "retail", 1); err != nil || name != "" {
		t.Fatalf("unpublish did not restore snapshot coverage, got %q %v", name, err)
	}
}

func TestItemNameNoExtraWriteAndResume(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
		(source_game, game, item_id, captured_at, name, source_sha256)
		VALUES ('retail', 'a', 1, 1000, 'Sword', 'sha-1')`)
	d.Exec(t, `SELECT pg_stat_reset_single_table_counters('wc_serve.item_name'::regclass)`)
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
		(source_game, game, item_id, captured_at, name, source_sha256)
		VALUES ('retail', 'a', 1, 1000, 'Sword', 'sha-1')
		ON CONFLICT DO NOTHING`)
	var ins, upd int64
	if err := d.Pool.QueryRow(ctx, `SELECT n_tup_ins, n_tup_upd FROM pg_stat_all_tables
		WHERE schemaname='wc_serve' AND relname='item_name'`).Scan(&ins, &upd); err != nil {
		t.Fatal(err)
	}
	if ins != 0 || upd != 0 {
		t.Fatalf("duplicate snapshot wrote dictionary rows ins=%d upd=%d", ins, upd)
	}
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
		(source_game, game, item_id, captured_at, name, source_sha256)
		VALUES ('retail', 'z', 1, 9000, 'Later Game', 'sha-z')`)
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
		(source_game, game, item_id, captured_at, name, source_sha256)
		VALUES ('retail', 'a', 1, 2000, 'Sword', 'sha-2')`)
	var at int64
	var stored string
	if err := d.Pool.QueryRow(ctx, `SELECT captured_at, name FROM wc_serve.item_name WHERE item_id=1 AND locale='en_US'`).Scan(&at, &stored); err != nil {
		t.Fatal(err)
	}
	if at != 2000 || stored != "Sword" {
		t.Fatalf("precedence after a newer same-name row and a losing game: %q at %d", stored, at)
	}
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
		(source_game, game, item_id, captured_at, name, source_sha256)
		VALUES ('retail', 'a', 1, 3000, 'Sword Corrected', 'sha-3')`)
	if err := d.Pool.QueryRow(ctx, `SELECT captured_at, name FROM wc_serve.item_name WHERE item_id=1`).Scan(&at, new(string)); err != nil {
		t.Fatal(err)
	}
	var corrected string
	if err := d.Pool.QueryRow(ctx, `SELECT name, captured_at FROM wc_serve.item_name WHERE item_id=1`).Scan(&corrected, &at); err != nil || corrected != "Sword Corrected" || at != 3000 {
		t.Fatalf("correction %q at %d (%v)", corrected, at, err)
	}
	d.Exec(t, `INSERT INTO wc_serve.item_name (source_game, locale, item_id, name, game, captured_at)
		VALUES ('retail', 'de_DE', 1, 'Schwert', 'a', 1)`)
	d.Exec(t, `INSERT INTO marketlens_import.local_auction_snapshots
		(source_game, game, item_id, captured_at, name, source_sha256)
		VALUES ('retail', 'a', 1, 4000, 'Sword Again', 'sha-4')`)
	var de string
	if err := d.Pool.QueryRow(ctx, `SELECT name FROM wc_serve.item_name WHERE locale='de_DE' AND item_id=1`).Scan(&de); err != nil || de != "Schwert" {
		t.Fatalf("en_US write changed de_DE %q %v", de, err)
	}

	d.Exec(t, `DELETE FROM wc_serve.item_name WHERE locale='en_US'`)
	d.Exec(t, `UPDATE wc.item_name_bootstrap SET next_page=0, end_page=3, done_at=NULL`)
	var page int64
	if err := d.Pool.QueryRow(ctx, `SELECT wc.item_name_bootstrap_step(1)`).Scan(&page); err != nil || page != 1 {
		t.Fatalf("first page %d %v", page, err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT next_page, done_at IS NOT NULL FROM wc.item_name_bootstrap`).Scan(&page, new(bool)); err != nil || page != 1 {
		t.Fatalf("cursor did not persist at %d %v", page, err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT wc.item_name_bootstrap_step(1)`).Scan(&page); err != nil || page != 1 {
		t.Fatalf("resume page %d %v", page, err)
	}
	var done bool
	if err := d.Pool.QueryRow(ctx, `SELECT done_at IS NOT NULL FROM wc.item_name_bootstrap`).Scan(&done); err != nil || done {
		t.Fatalf("bootstrap finished before the recorded end (%v done=%v)", err, done)
	}
}

func TestItemNameConcurrentImports(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errc := make(chan error, 2)
	for _, game := range []string{"a-side", "m-side"} {
		wg.Add(1)
		go func(game string) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				id := int64(1000)
				if game == "m-side" {
					id = 2000
				}
				id += int64(i)
				if _, err := d.Pool.Exec(ctx, `INSERT INTO marketlens_import.local_auction_snapshots
					(source_game, game, item_id, captured_at, name, source_sha256)
					VALUES ('retail', $1, $2, $3, $4, $5)`,
					game, id, int64(100+i), game+"-name", fmt.Sprintf("%s-%d", game, id)); err != nil {
					errc <- err
					return
				}
				if _, err := d.Pool.Exec(ctx, `INSERT INTO marketlens_import.local_auction_snapshots
					(source_game, game, item_id, captured_at, name, source_sha256)
					VALUES ('retail', $1, 50, $2, $3, $4)`,
					game, int64(5000+i), game, fmt.Sprintf("%s-50-%d", game, i)); err != nil {
					errc <- err
					return
				}
			}
		}(game)
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Fatal(err)
	}
	st, err := Open(ctx, d.URL, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	publishItemNames(t, d)
	names, err := st.SavedItemNames(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	if names[50] != "a-side" || len(names) < 80 {
		t.Fatalf("concurrent result winner=%q len=%d", names[50], len(names))
	}
}

func TestItemNamesMatchLivecopySample(t *testing.T) {
	liveURL := os.Getenv("WC_LIVECOPY_URL")
	if liveURL == "" {
		t.Skip("WC_LIVECOPY_URL not set")
	}
	d := testkit.New(t)
	ctx := context.Background()
	live, err := pgx.Connect(ctx, liveURL)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close(ctx)
	editions := []string{"retail", "classic", "forever", "mop-classic", "hardcore"}
	var n int
	for _, ed := range editions {
		rows, err := live.Query(ctx, `WITH pick AS (
			SELECT item_id FROM (
				SELECT DISTINCT item_id FROM marketlens_import.local_auction_snapshots
				WHERE source_game=$1 AND (hashtext(item_id::text) % 200) = 0
			) s LIMIT 80)
			SELECT a.game, a.item_id, a.captured_at, a.name, a.category, a.item_source, a.crafter, a.source_sha256
			FROM marketlens_import.local_auction_snapshots a JOIN pick USING (item_id)
			WHERE a.source_game=$1`, ed)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var game, sha string
			var name, category, itemSource, crafter *string
			var id, at int64
			if err := rows.Scan(&game, &id, &at, &name, &category, &itemSource, &crafter, &sha); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			if _, err := d.Pool.Exec(ctx, `INSERT INTO marketlens_import.local_auction_snapshots
				(source_game, game, item_id, captured_at, name, category, item_source, crafter, source_sha256)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING`,
				ed, game, id, at, name, category, itemSource, crafter, sha); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			n++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if n < 1000 {
		t.Fatalf("sample too small: %d rows", n)
	}
	st, err := Open(ctx, d.URL, d.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	publishItemNames(t, d)
	var dictBytes, heapBytes, indexBytes, dictRows int64
	var avgWidth float64
	if err := d.Pool.QueryRow(ctx, `SELECT pg_total_relation_size('wc_serve.item_name'),
		pg_relation_size('wc_serve.item_name'), pg_indexes_size('wc_serve.item_name'),
		count(*), coalesce(avg(pg_column_size(item_name.*)), 0)
		FROM wc_serve.item_name`).Scan(&dictBytes, &heapBytes, &indexBytes, &dictRows, &avgWidth); err != nil {
		t.Fatal(err)
	}
	t.Logf("dictionary total=%d heap=%d indexes=%d rows=%d avg_width=%.0f", dictBytes, heapBytes, indexBytes, dictRows, avgWidth)
	for _, ed := range editions {
		got, err := st.SavedItemNames(ctx, ed)
		if err != nil {
			t.Fatal(err)
		}
		want, err := st.savedItemNamesFromSnapshots(ctx, ed)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("%s dictionary %d snapshot winners %d", ed, len(got), len(want))
		}
		for id, name := range want {
			if got[id] != name {
				t.Fatalf("%s item %d dictionary %q snapshot %q", ed, id, got[id], name)
			}
		}
	}
	t.Logf("matched livecopy sample rows=%d", n)
}

func TestItemNamePrecedenceOnICUDatabase(t *testing.T) {
	admin := os.Getenv("WC_TEST_ADMIN_URL")
	if admin == "" {
		t.Skip("WC_TEST_ADMIN_URL not set")
	}
	ctx := context.Background()
	ac, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer ac.Close(ctx)
	var icu bool
	if err := ac.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_collation WHERE collprovider='i')`).Scan(&icu); err != nil {
		t.Fatal(err)
	}
	if !icu {
		t.Skip("server has no ICU collation")
	}
	const name = "wc_grok_icu_itemnames"
	if _, err := ac.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
		t.Fatal(err)
	}
	if _, err := ac.Exec(ctx, `CREATE DATABASE `+name+` TEMPLATE template0 LOCALE_PROVIDER icu ICU_LOCALE 'en-US'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			t.Log(err)
			return
		}
		defer c.Close(context.Background())
		if _, err := c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Log(err)
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if err := db.Migrate(ctx, conn, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	var provider, collate, icuLocale string
	if err := conn.QueryRow(ctx, `SELECT datlocprovider, datcollate, daticulocale FROM pg_database WHERE datname=current_database()`).Scan(&provider, &collate, &icuLocale); err != nil {
		t.Fatal(err)
	}
	if provider != "i" || !strings.HasPrefix(icuLocale, "en-US") {
		t.Fatalf("database provider %q icu %q collate %q", provider, icuLocale, collate)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO marketlens_import.local_auction_snapshots
		(source_game, game, item_id, captured_at, name, source_sha256) VALUES
		('retail', 'b-game', 7, 5000, 'Newer From Later Game', 'sha-b'),
		('retail', 'a-game', 7, 1000, 'Earlier Game Wins', 'sha-a1'),
		('retail', 'a-game', 7, 1500, 'Earlier Game Newest', 'sha-a2')`); err != nil {
		t.Fatal(err)
	}
	st, err := Open(ctx, u.String(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := conn.Exec(ctx, `UPDATE wc.item_name_bootstrap SET done_at = coalesce(done_at, now()) WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT wc.item_name_mark_ready(20)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT wc.item_name_publish()`); err != nil {
		t.Fatal(err)
	}
	got, err := st.SavedItemNames(ctx, "retail")
	if err != nil {
		t.Fatal(err)
	}
	if got[7] != "Earlier Game Newest" {
		t.Fatalf("ICU database changed COLLATE C precedence: %q (collate %s)", got[7], collate)
	}
	t.Logf("icu provider=%s locale=%s collate=%s", provider, icuLocale, collate)
}

func TestItemNameTieBreakAndPublishGate(t *testing.T) {
	d := testkit.New(t)
	ctx := context.Background()
	if _, err := d.Pool.Exec(ctx, `SELECT wc.item_name_publish()`); err == nil {
		t.Fatal("publish ran before readiness")
	}
	if _, err := d.Pool.Exec(ctx, `SELECT wc.item_name_mark_ready(5)`); err == nil {
		t.Fatal("readiness ran before bootstrap finished")
	}
	merge := func(first, second, crafter1, crafter2 string) {
		t.Helper()
		d.Exec(t, `DELETE FROM wc_serve.item_name WHERE item_id=7`)
		if _, err := d.Pool.Exec(ctx, `SELECT wc.item_name_merge(
			ARRAY['retail','retail'], ARRAY[7,7]::bigint[], ARRAY['same','same'], ARRAY[10,10]::bigint[],
			ARRAY[$1,$2], ARRAY[$3,$4], ARRAY[NULL,NULL]::text[], ARRAY[NULL,NULL]::text[])`,
			first, second, crafter1, crafter2); err != nil {
			t.Fatal(err)
		}
	}
	var name, crafter string
	merge("Zed", "Aye", "", "")
	if err := d.Pool.QueryRow(ctx, `SELECT name FROM wc_serve.item_name WHERE item_id=7`).Scan(&name); err != nil || name != "Aye" {
		t.Fatalf("tie break %q %v", name, err)
	}
	merge("Aye", "Zed", "", "")
	if err := d.Pool.QueryRow(ctx, `SELECT name FROM wc_serve.item_name WHERE item_id=7`).Scan(&name); err != nil || name != "Aye" {
		t.Fatalf("reversed tie break %q %v", name, err)
	}
	merge("Same", "Same", "Zed", "Abe")
	if err := d.Pool.QueryRow(ctx, `SELECT name, coalesce(crafter,'') FROM wc_serve.item_name WHERE item_id=7`).Scan(&name, &crafter); err != nil || name != "Same" || crafter != "Abe" {
		t.Fatalf("crafter tie %q %q %v", name, crafter, err)
	}
	d.Exec(t, `SELECT pg_stat_reset_single_table_counters('wc_serve.item_name'::regclass)`)
	if _, err := d.Pool.Exec(ctx, `SELECT wc.item_name_merge(
		ARRAY['retail','retail'], ARRAY[7,7]::bigint[], ARRAY['same','same'], ARRAY[10,10]::bigint[],
		ARRAY['Same','Same'], ARRAY['Zed','Abe'], ARRAY[NULL,NULL]::text[], ARRAY[NULL,NULL]::text[])`); err != nil {
		t.Fatal(err)
	}
	var ins, upd int64
	if err := d.Pool.QueryRow(ctx, `SELECT n_tup_ins, n_tup_upd FROM pg_stat_all_tables WHERE schemaname='wc_serve' AND relname='item_name'`).Scan(&ins, &upd); err != nil {
		t.Fatal(err)
	}
	if ins != 0 || upd != 0 {
		t.Fatalf("identical winner wrote ins=%d upd=%d", ins, upd)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT coalesce(crafter,'') FROM wc_serve.item_name WHERE item_id=7`).Scan(&crafter); err != nil || crafter != "Abe" {
		t.Fatalf("equal timestamp kept %q %v", crafter, err)
	}
}
