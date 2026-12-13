package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/serve"
)

func main() {
	dbURL := flag.String("db", os.Getenv("DATABASE_URL"), "PostgreSQL connection URL")
	flag.Parse()
	if *dbURL == "" {
		fmt.Fprintln(os.Stderr, "usage: wcpackparity -db <postgres-url>")
		os.Exit(2)
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, *dbURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect: %v\n", err)
		os.Exit(1)
	}
	defer pool.Close()

	rows, err := pool.Query(ctx, `SELECT DISTINCT source_game FROM wc.serve_pack_state ORDER BY 1`)
	if err != nil {
		fmt.Fprintf(os.Stderr, "editions: %v\n", err)
		os.Exit(1)
	}
	eds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		fmt.Fprintf(os.Stderr, "collect: %v\n", err)
		os.Exit(1)
	}
	if len(eds) == 0 {
		fmt.Fprintln(os.Stderr, "no editions in wc.serve_pack_state")
		os.Exit(1)
	}
	failed := false
	for _, ed := range eds {
		res, err := serve.VerifyPackParity(ctx, pool, ed)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%-20s ERROR: %v\n", ed, err)
			failed = true
			continue
		}
		status := "EXACT"
		if !res.TalentsMatch || !res.GearMatch {
			status = "DIFF"
			failed = true
		}
		fmt.Printf("%-20s %-5s talents=%d/%d gear=%d/%d items=%d/%d hash=%s/%s\n",
			res.Edition, status, res.TalentsGotRows, res.TalentsRefRows,
			res.GearGotRows, res.GearRefRows, res.GearItemsGot, res.GearItemsRef,
			res.GotHash, res.RefHash)
		if !res.TalentsMatch {
			fmt.Printf("  talents diff: %s\n", res.TalentsDiff)
		}
		if !res.GearMatch {
			fmt.Printf("  gear diff:    %s\n", res.GearDiff)
		}
	}
	if failed {
		os.Exit(1)
	}
}
