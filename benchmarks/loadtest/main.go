// Command loadtest is a small, dependency-free HTTP load generator used for the
// numbers in docs/BENCHMARKS.md. It reports observed latency percentiles and
// throughput; it does not extrapolate or simulate results.
package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	url := flag.String("url", "http://127.0.0.1:8080/version", "request URL")
	host := flag.String("host", "go-api.localhost", "Host header (empty to use the URL host)")
	requests := flag.Int("n", 1000, "total requests")
	concurrency := flag.Int("c", 32, "concurrent workers")
	cookie := flag.String("cookie", "", "Cookie header value")
	flag.Parse()

	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        *concurrency * 2,
			MaxIdleConnsPerHost: *concurrency * 2,
			MaxConnsPerHost:     *concurrency * 2,
			DisableCompression:  true,
		},
	}

	var next int64
	var mu sync.Mutex
	latencies := make([]time.Duration, 0, *requests)
	var failures int64
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < *concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if atomic.AddInt64(&next, 1) > int64(*requests) {
					return
				}
				req, err := http.NewRequest(http.MethodGet, *url, nil)
				if err != nil {
					atomic.AddInt64(&failures, 1)
					continue
				}
				if *host != "" {
					req.Host = *host
				}
				if *cookie != "" {
					req.Header.Set("Cookie", *cookie)
				}
				began := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					atomic.AddInt64(&failures, 1)
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode >= 500 {
					atomic.AddInt64(&failures, 1)
				}
				mu.Lock()
				latencies = append(latencies, time.Since(began))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	pct := func(p float64) time.Duration {
		if len(latencies) == 0 {
			return 0
		}
		idx := int(float64(len(latencies)-1) * p)
		return latencies[idx]
	}
	fmt.Printf("target=%s host=%s requests=%d concurrency=%d\n", *url, *host, *requests, *concurrency)
	fmt.Printf("elapsed=%s throughput=%.1f req/s failures=%d\n", elapsed.Round(time.Millisecond),
		float64(*requests)/elapsed.Seconds(), failures)
	fmt.Printf("latency p50=%s p95=%s p99=%s max=%s\n",
		pct(0.50).Round(time.Microsecond), pct(0.95).Round(time.Microsecond),
		pct(0.99).Round(time.Microsecond), pct(1).Round(time.Microsecond))
	if len(latencies) != *requests {
		fmt.Fprintf(os.Stderr, "note: %d of %d requests completed\n", len(latencies), *requests)
	}
}
