// Package telemetry exposes bounded runtime and pool diagnostics on loopback.
package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"net"
	"net/http"
	"net/netip"
	"os"
	"runtime"
	"time"
)

func Pool(pool *pgxpool.Pool) any {
	s := pool.Stat()
	return map[string]any{"total": s.TotalConns(), "acquired": s.AcquiredConns(), "idle": s.IdleConns(), "max": s.MaxConns(), "acquire_count": s.AcquireCount(), "acquire_duration_ns": s.AcquireDuration().Nanoseconds(), "empty_acquire_count": s.EmptyAcquireCount(), "canceled_acquire_count": s.CanceledAcquireCount()}
}

func Start(ctx context.Context, pools func() any) error {
	addr := os.Getenv("WC_METRICS_ADDR")
	if addr == "" {
		return nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return fmt.Errorf("WC_METRICS_ADDR must bind a loopback IP")
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		sample := struct {
			At            time.Time `json:"at"`
			Goroutines    int       `json:"goroutines"`
			HeapAlloc     uint64    `json:"heap_alloc_bytes"`
			HeapInuse     uint64    `json:"heap_inuse_bytes"`
			HeapSys       uint64    `json:"heap_sys_bytes"`
			Sys           uint64    `json:"runtime_sys_bytes"`
			GCCycles      uint32    `json:"gc_cycles"`
			GCPauseNS     uint64    `json:"gc_pause_total_ns"`
			GCCPUFraction float64   `json:"gc_cpu_fraction"`
			Pools         any       `json:"pools"`
		}{time.Now().UTC(), runtime.NumGoroutine(), memory.HeapAlloc, memory.HeapInuse, memory.HeapSys, memory.Sys, memory.NumGC, memory.PauseTotalNs, memory.GCCPUFraction, pools()}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(sample)
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 4096}
	go func() { <-ctx.Done(); _ = server.Close() }()
	go func() { _ = server.Serve(listener) }()
	return nil
}
