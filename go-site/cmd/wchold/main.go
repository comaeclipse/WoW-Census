// Command wchold runs one command inside the server-wide PostgreSQL budget
// (ARCHITECTURE.md §6): it waits until the budget admits a heavy job (or,
// with -bootstrap, the single bootstrap), runs the command, and releases the
// slot when the command exits. Every one-off heavy command on the Go server
// (wowcensus MCP jobs, backfills, rebuilds, psql scripts) runs through it.
//
//	wchold [-bootstrap] [-wait 30m] -- command [args...]
//
// It logs in as the maintenance role (WC_MAINT_URL, else DATABASE_URL) so a
// one-off never takes the worker role's connections, and keeps only the lease
// connection while the command runs. WC_HEAVY_SLOTS and WC_TEMP_BUDGET_GIB
// come from the worker's environment files. Exit status: the command's, or 75 when not admitted.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"wowcensus.io/go-site/internal/worker/census"
	"wowcensus.io/go-site/internal/worker/sched"
)

const exitNotAdmitted = 75

func main() {
	bootstrap := flag.Bool("bootstrap", false, "take the single bootstrap lock as well as a heavy slot")
	wait := flag.Duration("wait", 30*time.Minute, "how long to wait for admission (0 = try once)")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: wchold [-bootstrap] [-wait 30m] -- command [args...]")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	url := os.Getenv("WC_MAINT_URL")
	if url == "" {
		url = os.Getenv("DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		log.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	b := sched.BudgetFromEnv(pool, []string{census.CollectionConsumer}, log.Printf)
	lease, err := b.Wait(ctx, *bootstrap, *wait, 5*time.Second)
	if err != nil {
		log.Printf("wchold: not admitted: %v", err)
		if errors.Is(err, sched.ErrDeferred) {
			os.Exit(exitNotAdmitted)
		}
		os.Exit(1)
	}
	pool.Close() // the probe pool; the lease keeps its own connection
	kind := "heavy"
	if *bootstrap {
		kind = "bootstrap"
	}
	log.Printf("wchold: admitted (%s); running %q", kind, args)

	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "WC_BUDGET_HELD="+kind)
	if err := cmd.Start(); err != nil {
		lease.Release()
		log.Fatal(err)
	}
	// Forward termination to the command; the slot is held until it exits.
	go func() {
		<-ctx.Done()
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}()
	err = cmd.Wait()
	lease.Release()
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		os.Exit(ee.ExitCode())
	default:
		log.Fatal(err)
	}
}
