package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// diagnostics is the operator's single read for "is this installation able to
// work, and how old is its last proof?". It is administrator-only because it
// describes the host, and it never includes a secret, a token, a decrypted
// environment value or a backup's contents.
//
// A section that cannot be read says so with an error. It never reports a stale
// value as current: every measurement carries the time it was taken.
func (s *Server) diagnostics(w http.ResponseWriter, r *http.Request) {
	if !user(r).IsAdmin {
		forbidden(w, "admin_required", "installation diagnostics are administrator-only")
		return
	}
	now := time.Now().UTC()
	out := map[string]any{
		"generated_at": now,
		"version":      s.version(),
	}

	// Docker connectivity: a real ping with a bound, not the cached version.
	start := time.Now()
	dCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	dErr := s.DK.Ping(dCtx)
	cancel()
	docker := map[string]any{
		"reachable":   dErr == nil,
		"latency_ms":  time.Since(start).Milliseconds(),
		"api_version": s.DK.Version(),
	}
	if dErr != nil {
		docker["error"] = dErr.Error()
	}
	out["docker"] = docker

	// Database connectivity and pool state.
	start = time.Now()
	dbCtx, cancel2 := context.WithTimeout(r.Context(), 3*time.Second)
	dbErr := s.St.Pool().Ping(dbCtx)
	cancel2()
	stat := s.St.Pool().Stat()
	database := map[string]any{
		"reachable":   dbErr == nil,
		"latency_ms":  time.Since(start).Milliseconds(),
		"total_conns": stat.TotalConns(), "idle_conns": stat.IdleConns(),
		"acquired_conns": stat.AcquiredConns(), "max_conns": stat.MaxConns(),
	}
	if dbErr != nil {
		database["error"] = dbErr.Error()
	}
	out["database"] = database

	// Queue, worker presence and the last reconciliation pass.
	if q, err := s.St.QueueDepth(r.Context()); err == nil {
		out["queue_depth"] = q
	} else {
		out["queue_depth"] = map[string]any{"available": false, "error": err.Error()}
	}
	if workers, err := s.St.WorkerPresence(r.Context()); err == nil {
		out["workers"] = workers
	} else {
		out["workers"] = map[string]any{"available": false, "error": err.Error()}
	}
	if last, err := s.St.LastReconcileRun(r.Context()); err == nil && last.ID != 0 {
		out["last_reconciliation"] = map[string]any{
			"finished_at": last.FinishedAt, "ok": last.OK,
			"docker_available": last.DockerAvailable, "duration_ms": last.DurationMS,
			"age_seconds": int(now.Sub(last.FinishedAt).Seconds()),
		}
	} else {
		out["last_reconciliation"] = map[string]any{"available": false}
	}
	out["disk"] = diskUsage("/")

	// Backups are created by scripts/backup.sh and scripts/volume-backup.sh. The
	// API reports what it can see in the configured directory and the age; it
	// does not verify that a backup restores (that needs a rehearsal).
	out["backups"] = s.backupStatus(now)
	out["release"] = s.releaseStatus()
	out["note"] = "every value is a measurement taken at generated_at; a section with available=false was not measured"
	writeJSON(w, http.StatusOK, out)
}

// newestFile returns the most recent regular file matching the pattern.
func newestFile(dir, pattern string) (string, time.Time, int64) {
	entries, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil || len(entries) == 0 {
		return "", time.Time{}, 0
	}
	sort.Strings(entries)
	var newest string
	var at time.Time
	var size int64
	for _, path := range entries {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if at.IsZero() || info.ModTime().After(at) {
			newest, at, size = path, info.ModTime().UTC(), info.Size()
		}
	}
	return newest, at, size
}

func (s *Server) backupStatus(now time.Time) map[string]any {
	dir := s.Cfg.BackupDir
	out := map[string]any{"directory_configured": dir != "", "directory": dir}
	if dir == "" {
		out["available"] = false
		out["reason"] = "DOCKYARD_BACKUP_DIR is not set, so backup age cannot be reported"
		return out
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		out["available"] = false
		out["reason"] = "the backup directory is not readable"
		return out
	}
	dbFile, dbAt, dbSize := newestFile(dir, "*.dump")
	volFile, volAt, volSize := newestFile(dir, "*.tar.gz")
	out["available"] = dbAt.IsZero() == false
	if dbAt.IsZero() {
		out["last_database_backup"] = map[string]any{"available": false}
	} else {
		out["last_database_backup"] = map[string]any{
			"file": filepath.Base(dbFile), "created_at": dbAt,
			"age_seconds": int(now.Sub(dbAt).Seconds()), "bytes": dbSize,
		}
	}
	if volAt.IsZero() {
		out["last_volume_backup"] = map[string]any{"available": false}
	} else {
		out["last_volume_backup"] = map[string]any{
			"file": filepath.Base(volFile), "created_at": volAt,
			"age_seconds": int(now.Sub(volAt).Seconds()), "bytes": volSize,
		}
	}
	out["note"] = "age is measured from the newest file in the directory; a file existing is not proof that it restores"
	return out
}

// releaseStatus reads the release evidence if the directory is mounted. It does
// not claim a signature exists when the directory is absent or unreadable.
func (s *Server) releaseStatus() map[string]any {
	dir := s.Cfg.ReleaseDir
	out := map[string]any{"directory_configured": dir != "", "directory": dir}
	if dir == "" {
		out["available"] = false
		out["reason"] = "DOCKYARD_RELEASE_DIR is not set, so release evidence is not available"
		return out
	}
	var manifest struct {
		Version      string `json:"version"`
		Commit       string `json:"commit"`
		ImageID      string `json:"image_id"`
		ImageDigest  string `json:"image_digest"`
		Govulncheck  string `json:"govulncheck"`
		ImageScan    string `json:"image_scan_high_critical"`
		FrontendScan string `json:"frontend_scan_high_critical"`
		TrivyVersion string `json:"trivy_version"`
	}
	body, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		out["available"] = false
		out["reason"] = "manifest.json is not readable in the release directory"
		return out
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		out["available"] = false
		out["reason"] = "manifest.json is not valid JSON"
		return out
	}
	out["available"] = true
	out["version"] = manifest.Version
	out["commit"] = manifest.Commit
	out["image_id"] = manifest.ImageID
	out["image_digest"] = manifest.ImageDigest
	out["scans"] = map[string]any{
		"govulncheck":            manifest.Govulncheck,
		"image_high_critical":    manifest.ImageScan,
		"frontend_high_critical": manifest.FrontendScan,
		"trivy_version":          manifest.TrivyVersion,
	}
	if sig, err := os.ReadFile(filepath.Join(dir, "signing.json")); err == nil {
		var signing struct {
			Signed   bool   `json:"signed"`
			Verified bool   `json:"verified"`
			Identity string `json:"signing_identity_sha256"`
			Scheme   string `json:"scheme"`
		}
		if json.Unmarshal(sig, &signing) == nil {
			out["signature"] = map[string]any{
				"signed": signing.Signed, "verified": signing.Verified,
				"identity_sha256": signing.Identity, "scheme": signing.Scheme,
			}
		}
	} else {
		out["signature"] = map[string]any{"available": false, "reason": "signing.json is not present"}
	}
	if statement, err := os.ReadFile(filepath.Join(dir, "release-statement.json")); err == nil {
		sum := sha256.Sum256(statement)
		out["statement_sha256"] = hex.EncodeToString(sum[:])
	}
	return out
}
