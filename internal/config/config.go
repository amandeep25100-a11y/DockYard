// Package config loads Dockyard's runtime configuration from the environment.
// Everything has an explicit default so a fresh checkout can boot locally.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	// Identity
	Env        string
	APIAddr    string
	ProxyAddr  string
	PublicHost string // base domain for generated app hostnames, e.g. "localhost"
	ProxyPort  int    // public port of the edge proxy, used to build URLs
	APIBaseURL string // externally reachable API origin (OAuth callbacks), e.g. http://127.0.0.1:8090

	// Storage
	DatabaseURL       string
	EncryptionKeyFile string

	// Sessions
	CookieSecure  bool
	SessionTTL    time.Duration
	SessionCookie string

	// Docker / build
	DockerHost    string
	BuildRoot     string // scratch directory for repository checkouts
	BuildTimeout  time.Duration
	BuildMemoryMB int64
	BuildCPUs     float64

	// Deploy/runtime
	HealthTimeout     time.Duration
	HealthInterval    time.Duration
	DefaultPort       int
	DefaultHealthPath string
	ContainerMemoryMB int64
	ContainerCPUs     float64
	ContainerPids     int64
	StopGracePeriod   time.Duration

	// Worker
	WorkerID          string
	WorkerConcurrency int
	LeaseDuration     time.Duration
	MetricsInterval   time.Duration
	// StallThreshold is how long a carrier state may go without a state change
	// and without a renewed build lease before it is reported as stalled.
	StallThreshold time.Duration

	// Resource governance. These are platform-wide bounds: a project cannot
	// raise them, it can only wait.
	ProjectBuildConcurrency int // builds one project may run at once
	MaxQueueDepth           int // queued builds accepted before new ones are refused
	DiskWarnPercent         int // used space that triggers a warning
	DiskCriticalPercent     int // used space that stops new builds

	// GitHub (optional; absence is reported, never faked)
	GitHubClientID      string
	GitHubClientSecret  string
	GitHubWebhookSecret string
	GitHubBaseURL       string
	GitHubOAuthBaseURL  string

	// Operator evidence. Both are optional and are reported as unavailable
	// when unset, never guessed.
	BackupDir  string // directory that holds database and volume backups
	ReleaseDir string // directory that holds the release manifest and signature

	// Limits
	RateLimitPerMinute int
	MaxBodyBytes       int64
}

func Load() (*Config, error) {
	c := &Config{
		Env:                     env("DOCKYARD_ENV", "development"),
		APIAddr:                 env("DOCKYARD_API_ADDR", "127.0.0.1:8090"),
		ProxyAddr:               env("DOCKYARD_PROXY_ADDR", "127.0.0.1:8080"),
		PublicHost:              env("DOCKYARD_PUBLIC_HOST", "localhost"),
		ProxyPort:               envInt("DOCKYARD_PROXY_PORT", 8080),
		APIBaseURL:              strings.TrimRight(env("DOCKYARD_API_BASE_URL", "http://127.0.0.1:8090"), "/"),
		DatabaseURL:             env("DATABASE_URL", "postgres://dockyard:dockyard@127.0.0.1:55432/dockyard?sslmode=disable"),
		EncryptionKeyFile:       env("DOCKYARD_ENCRYPTION_KEY_FILE", "./secrets/encryption.key"),
		CookieSecure:            envBool("DOCKYARD_COOKIE_SECURE", false),
		SessionTTL:              envDur("DOCKYARD_SESSION_TTL", 7*24*time.Hour),
		SessionCookie:           "dockyard_session",
		DockerHost:              env("DOCKER_HOST", "unix:///var/run/docker.sock"),
		BuildRoot:               env("DOCKYARD_BUILD_ROOT", "/tmp/dockyard-build"),
		BuildTimeout:            envDur("DOCKYARD_BUILD_TIMEOUT", 15*time.Minute),
		BuildMemoryMB:           int64(envInt("DOCKYARD_BUILD_MEMORY_MB", 2048)),
		BuildCPUs:               envFloat("DOCKYARD_BUILD_CPUS", 2),
		HealthTimeout:           envDur("DOCKYARD_HEALTH_TIMEOUT", 60*time.Second),
		HealthInterval:          envDur("DOCKYARD_HEALTH_INTERVAL", 1*time.Second),
		DefaultPort:             envInt("DOCKYARD_DEFAULT_PORT", 8080),
		DefaultHealthPath:       env("DOCKYARD_DEFAULT_HEALTH_PATH", "/"),
		ContainerMemoryMB:       int64(envInt("DOCKYARD_CONTAINER_MEMORY_MB", 512)),
		ContainerCPUs:           envFloat("DOCKYARD_CONTAINER_CPUS", 1),
		ContainerPids:           int64(envInt("DOCKYARD_CONTAINER_PIDS", 256)),
		StopGracePeriod:         envDur("DOCKYARD_STOP_GRACE", 10*time.Second),
		WorkerID:                env("DOCKYARD_WORKER_ID", ""),
		WorkerConcurrency:       envInt("DOCKYARD_WORKER_CONCURRENCY", 2),
		LeaseDuration:           envDur("DOCKYARD_LEASE_DURATION", 2*time.Minute),
		MetricsInterval:         envDur("DOCKYARD_METRICS_INTERVAL", 10*time.Second),
		StallThreshold:          envDur("DOCKYARD_STALL_THRESHOLD", 5*time.Minute),
		ProjectBuildConcurrency: envInt("DOCKYARD_PROJECT_BUILD_CONCURRENCY", 1),
		MaxQueueDepth:           envInt("DOCKYARD_MAX_QUEUE", 50),
		DiskWarnPercent:         envInt("DOCKYARD_DISK_WARN_PERCENT", 85),
		DiskCriticalPercent:     envInt("DOCKYARD_DISK_CRITICAL_PERCENT", 95),
		GitHubClientID:          env("GITHUB_CLIENT_ID", ""),
		GitHubClientSecret:      env("GITHUB_CLIENT_SECRET", ""),
		GitHubWebhookSecret:     env("GITHUB_WEBHOOK_SECRET", ""),
		GitHubBaseURL:           env("GITHUB_BASE_URL", "https://api.github.com"),
		GitHubOAuthBaseURL:      env("GITHUB_OAUTH_BASE_URL", "https://github.com"),
		BackupDir:               env("DOCKYARD_BACKUP_DIR", "./backups"),
		ReleaseDir:              env("DOCKYARD_RELEASE_DIR", ""),
		RateLimitPerMinute:      envInt("DOCKYARD_RATE_LIMIT", 240),
		MaxBodyBytes:            int64(envInt("DOCKYARD_MAX_BODY_BYTES", 1<<20)),
	}
	if c.WorkerID == "" {
		host, _ := os.Hostname()
		c.WorkerID = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	if strings.TrimSpace(c.DatabaseURL) == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}
	if c.ProxyPort <= 0 || c.ProxyPort > 65535 {
		return nil, fmt.Errorf("DOCKYARD_PROXY_PORT out of range")
	}
	if c.ProjectBuildConcurrency < 1 {
		return nil, fmt.Errorf("DOCKYARD_PROJECT_BUILD_CONCURRENCY must be at least 1")
	}
	if c.MaxQueueDepth < 1 {
		return nil, fmt.Errorf("DOCKYARD_MAX_QUEUE must be at least 1")
	}
	if c.DiskWarnPercent <= 0 || c.DiskWarnPercent >= 100 ||
		c.DiskCriticalPercent <= c.DiskWarnPercent || c.DiskCriticalPercent > 100 {
		return nil, fmt.Errorf("disk thresholds must satisfy 0 < warn < critical <= 100")
	}
	return c, nil
}

// AppURL builds the externally reachable URL for a project subdomain.
// Local development uses *.localhost, which browsers resolve to loopback.
func (c *Config) AppURL(subdomain string) string {
	host := subdomain + "." + c.PublicHost
	if c.ProxyPort == 80 {
		return "http://" + host
	}
	return fmt.Sprintf("http://%s:%d", host, c.ProxyPort)
}

// RegisteredDomain reports whether the base domain is a local-only domain.
func (c *Config) LocalOnlyDomain() bool {
	h := strings.ToLower(c.PublicHost)
	return h == "localhost" || strings.HasSuffix(h, ".localhost") || h == "127.0.0.1"
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envFloat(k string, def float64) float64 {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return def
}

func envBool(k string, def bool) bool {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}
