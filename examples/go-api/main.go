// Demo application for Dockyard. Deliberately dependency-free so it builds
// quickly and its behaviour is obvious.
package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"time"
)

//go:embed VERSION
var version string

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	started := time.Now()
	mux := http.NewServeMux()

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"service": "go-api", "version": version, "commit": os.Getenv("COMMIT_SHA"),
		})
	})
	// /work?ms=250 performs a real CPU-bound loop, used to create a controlled
	// workload for the resource-monitoring demo.
	mux.HandleFunc("/work", func(w http.ResponseWriter, r *http.Request) {
		ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
		if ms <= 0 || ms > 5000 {
			ms = 100
		}
		deadline := time.Now().Add(time.Duration(ms) * time.Millisecond)
		var acc uint64
		for time.Now().Before(deadline) {
			for i := 0; i < 100000; i++ {
				acc += uint64(i) * 31
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"worked_ms": ms, "acc": acc})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"service": "go-api", "version": version,
			"uptime_seconds": int(time.Since(started).Seconds()),
			"go": runtime.Version(), "host": os.Getenv("HOSTNAME"),
		})
	})

	log.Printf("go-api %s listening on :%s", version, port)
	srv := &http.Server{Addr: ":" + port, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
