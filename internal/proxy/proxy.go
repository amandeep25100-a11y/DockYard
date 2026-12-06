// Package proxy is Dockyard's edge data plane.
//
// It exists instead of an off-the-shelf reverse proxy for three concrete
// reasons: health-aware routing needs live container state, the platform must
// record real per-application request metrics, and deployments need an atomic
// traffic switch. Routes are read from PostgreSQL and only ever point at a
// RUNNING (or transiently DEPLOYING) deployment.
package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dockyard/dockyard/internal/config"
	"github.com/dockyard/dockyard/internal/store"
)

const routeTTL = time.Second

type Proxy struct {
	cfg *config.Config
	st  *store.Store
	log *slog.Logger

	routes    atomic.Pointer[map[string]store.RouteTarget]
	refreshed atomic.Int64
	refreshMu sync.Mutex
	rp        *httputil.ReverseProxy
	transport *http.Transport

	mu      sync.Mutex
	metrics map[metricKey]*metricAgg
	started time.Time
}

type metricKey struct {
	projectID    string
	deploymentID string
	bucket       time.Time
}

type metricAgg struct {
	requests int
	errors   int
	latency  int64
	max      int
}

func New(cfg *config.Config, st *store.Store, log *slog.Logger) *Proxy {
	p := &Proxy{
		cfg: cfg, st: st, log: log,
		metrics: map[metricKey]*metricAgg{},
		started: time.Now(),
	}
	p.transport = &http.Transport{
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}
	p.rp = &httputil.ReverseProxy{
		Transport:     p.transport,
		FlushInterval: 100 * time.Millisecond,
		Rewrite: func(pr *httputil.ProxyRequest) {
			target, _ := pr.In.Context().Value(targetKey{}).(store.RouteTarget)
			u := &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", target.HostPort)}
			pr.SetURL(u)
			// SetXForwarded overwrites client-supplied X-Forwarded-* headers, so
			// an application cannot be tricked by forged forwarding headers.
			pr.SetXForwarded()
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Set("X-Dockyard-Project", target.ProjectSlug)
			pr.Out.Header.Set("X-Dockyard-Deployment", target.DeploymentID)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			p.log.Warn("upstream request failed", "host", r.Host, "path", r.URL.Path, "error", err)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintln(w, "Dockyard edge: the application did not respond. This request is recorded as a 502.")
		},
	}
	return p
}

type targetKey struct{}

func (p *Proxy) Handler() http.Handler { return http.HandlerFunc(p.serve) }

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request) {
	// Refuse ambiguous request framing rather than letting two parsers disagree.
	// Go's server normalizes Transfer-Encoding, but an explicit policy check is
	// cheap and makes the rejection visible to a scanner.
	if len(r.TransferEncoding) > 0 && (r.ContentLength > 0 || r.Header.Get("Content-Length") != "") {
		http.Error(w, "Dockyard edge: ambiguous request framing rejected", http.StatusBadRequest)
		return
	}
	host := strings.ToLower(hostOnly(r.Host))
	base := strings.ToLower(p.cfg.PublicHost)

	if host == base || host == "127.0.0.1" || host == "localhost" {
		if r.URL.Path == "/__dockyard/health" {
			p.healthJSON(w)
			return
		}
		p.landing(w, r)
		return
	}
	sub := ""
	if strings.HasSuffix(host, "."+base) {
		sub = strings.TrimSuffix(host, "."+base)
	} else if strings.HasSuffix(host, "."+base+":"+strconv.Itoa(p.cfg.ProxyPort)) {
		sub = strings.TrimSuffix(host, "."+base+":"+strconv.Itoa(p.cfg.ProxyPort))
	}
	if sub == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, "Dockyard edge: no application is registered for host %q.\n", r.Host)
		return
	}
	routes := p.currentRoutes(r.Context())
	target, ok := routes[sub]
	if !ok {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, "Dockyard edge: no application is registered at %s.\n", sub)
		return
	}
	if !target.Healthy || target.HostPort == 0 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, "Dockyard edge: %s is deployed but not currently healthy. No traffic was forwarded.\n", sub)
		p.record(target, http.StatusServiceUnavailable, 0)
		return
	}

	started := time.Now()
	rec := &responseRecorder{ResponseWriter: w, status: http.StatusOK}
	ctx := context.WithValue(r.Context(), targetKey{}, target)
	p.rp.ServeHTTP(rec, r.WithContext(ctx))
	p.record(target, rec.status, time.Since(started))
	p.log.Info("edge_request",
		"host", sub, "method", r.Method, "path", r.URL.Path,
		"status", rec.status, "bytes", rec.bytes,
		"duration_ms", time.Since(started).Milliseconds())
}

func (p *Proxy) landing(w http.ResponseWriter, r *http.Request) {
	routes := p.currentRoutes(r.Context())
	names := make([]string, 0, len(routes))
	for name := range routes {
		names = append(names, name)
	}
	sort.Strings(names)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintln(w, "Dockyard edge is running.")
	fmt.Fprintf(w, "Base domain: %s\n", p.cfg.PublicHost)
	fmt.Fprintln(w, "Applications are served from <project>."+p.cfg.PublicHost+".")
	if len(names) == 0 {
		fmt.Fprintln(w, "No routes are currently registered.")
		return
	}
	fmt.Fprintln(w, "Registered hosts:")
	for _, n := range names {
		fmt.Fprintf(w, "  - %s.%s\n", n, p.cfg.PublicHost)
	}
}

func (p *Proxy) healthJSON(w http.ResponseWriter) {
	routes := p.currentRoutes(context.Background())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "ok", "role": "edge",
		"routes": len(routes), "uptime_seconds": int(time.Since(p.started).Seconds()),
		"route_source": "postgres:routes", "route_cache_ttl_seconds": int(routeTTL.Seconds()),
	})
}

func (p *Proxy) currentRoutes(ctx context.Context) map[string]store.RouteTarget {
	if routes := p.routes.Load(); routes != nil && time.Since(time.Unix(0, p.refreshed.Load())) < routeTTL {
		return *routes
	}
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	if routes := p.routes.Load(); routes != nil && time.Since(time.Unix(0, p.refreshed.Load())) < routeTTL {
		return *routes
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	fresh, err := p.st.RouteTargets(ctx)
	if err != nil {
		p.log.Warn("refresh routes failed; serving last known table", "error", err)
		if routes := p.routes.Load(); routes != nil {
			return *routes
		}
		return map[string]store.RouteTarget{}
	}
	p.routes.Store(&fresh)
	p.refreshed.Store(time.Now().UnixNano())
	return fresh
}

func (p *Proxy) record(t store.RouteTarget, status int, latency time.Duration) {
	if t.ProjectID == "" {
		return
	}
	bucket := time.Now().UTC().Truncate(time.Minute)
	key := metricKey{projectID: t.ProjectID, deploymentID: t.DeploymentID, bucket: bucket}
	p.mu.Lock()
	agg, ok := p.metrics[key]
	if !ok {
		agg = &metricAgg{}
		p.metrics[key] = agg
	}
	agg.requests++
	if status >= 500 || status == 401 || status == 403 {
		agg.errors++
	}
	ms := latency.Milliseconds()
	agg.latency += ms
	if int(ms) > agg.max {
		agg.max = int(ms)
	}
	p.mu.Unlock()
}

// Run starts the background loops: periodic route refresh and durable metrics
// flushing. Metrics are aggregated in memory for at most 5 seconds.
func (p *Proxy) Run(ctx context.Context) {
	go func() {
		t := time.NewTicker(routeTTL)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				p.currentRoutes(ctx)
			}
		}
	}()
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				p.flushMetrics(context.WithoutCancel(ctx))
				return
			case <-t.C:
				p.flushMetrics(ctx)
			}
		}
	}()
}

func (p *Proxy) flushMetrics(ctx context.Context) {
	p.mu.Lock()
	if len(p.metrics) == 0 {
		p.mu.Unlock()
		return
	}
	rows := make([]store.RequestMetricRow, 0, len(p.metrics))
	for key, agg := range p.metrics {
		rows = append(rows, store.RequestMetricRow{
			ProjectID: key.projectID, DeploymentID: key.deploymentID, Bucket: key.bucket,
			Requests: agg.requests, Errors: agg.errors,
			LatencySumMS: agg.latency, LatencyMaxMS: agg.max,
		})
	}
	p.metrics = map[metricKey]*metricAgg{}
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := p.st.AddRequestMetrics(ctx, rows); err != nil {
		p.log.Warn("flush request metrics", "rows", len(rows), "error", err)
	}
}

func hostOnly(raw string) string {
	if i := strings.Index(raw, ":"); i >= 0 && !strings.Contains(raw[i:], "]") {
		return raw[:i]
	}
	return raw
}

type responseRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *responseRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseRecorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *responseRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack keeps WebSocket upgrades working through the wrapper.
func (r *responseRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("underlying response writer does not support hijacking")
	}
	return h.Hijack()
}
