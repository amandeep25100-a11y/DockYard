package api

import (
	"context"
	"net/http"
	"time"

	"github.com/dockyard/dockyard/internal/cache"
	"github.com/dockyard/dockyard/internal/store"
)

// Build-cache management is an installation-level operator action. Cache
// records carry no project ownership, so the endpoint is admin-only and the
// response says so instead of implying tenant isolation.

const minKeepStorageBytes = 64 << 20 // 64 MiB: never ask the engine to keep nothing

// buildCache reports the engine's cache accounting and what a reclamation would
// consider. It never prunes. A Docker outage is reported as unavailable with a
// reason, not as an empty cache.
func (s *Server) buildCache(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	if !u.IsAdmin {
		forbidden(w, "admin_required", "build-cache inventory is installation-level; an administrator must read it")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	inv := cache.Inventory{CheckedAt: time.Now().UTC(), Source: "docker-engine:/system/df BuildCache"}
	plan := cache.Plan{Ownership: cache.OwnershipStatement}
	df, err := s.DK.DiskUsage(ctx)
	if err != nil {
		inv.Available = false
		inv.Error = err.Error()
	} else {
		inv = cache.Measure(df)
		plan = cache.BuildPlan(df, 0, 0, 50)
	}

	reclaims, rerr := s.St.CacheReclaims(r.Context(), 10)
	if rerr != nil {
		s.Log.Warn("read cache reclaims", "error", rerr)
	}
	var last any
	if len(reclaims) > 0 {
		last = reclaims[0]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"inventory":       inv,
		"plan":            plan,
		"min_keep_bytes":  minKeepStorageBytes,
		"recent_reclaims": reclaims,
		"last_reclaim":    last,
		"scope":           "installation",
		"note":            "cache figures come from the Docker engine; Dockyard does not estimate them",
	})
}

type cacheReclaimRequest struct {
	Confirm          string `json:"confirm"`
	KeepStorageBytes int64  `json:"keep_storage_bytes"`
	MaxBytes         int64  `json:"max_bytes"`
}

// reclaimBuildCache prunes unused BuildKit cache after an explicit operator
// request. It is bounded by a keep budget and a maximum-reclaim request, holds a
// database lease so two operators cannot run it at once, measures the result
// from two real inventories, and verifies that volumes, containers and images
// were not touched.
func (s *Server) reclaimBuildCache(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	if !u.IsAdmin {
		forbidden(w, "admin_required", "only an instance administrator can reclaim build cache")
		return
	}
	var req cacheReclaimRequest
	if err := decodeJSON(w, r, &req, 8<<10); err != nil {
		badRequest(w, "invalid_body", "invalid JSON body: "+err.Error())
		return
	}
	if req.Confirm != "reclaim-build-cache" {
		badRequest(w, "confirmation_required",
			`send {"confirm":"reclaim-build-cache"} to confirm this installation-level action`)
		return
	}
	if req.KeepStorageBytes < minKeepStorageBytes {
		badRequest(w, "keep_budget_too_small",
			"keep_storage_bytes must be at least 67108864 (64 MiB); a prune with no keep budget is refused")
		return
	}
	if req.MaxBytes <= 0 {
		badRequest(w, "max_bytes_required",
			"max_bytes must be positive: say how much cache you ask the engine to remove")
		return
	}

	owner := "cache-reclaim:" + userID(r) + ":" + requestID()
	got, err := s.St.TryAcquireReconcileLease(r.Context(), "build-cache-reclaim", owner, 5*time.Minute)
	if err != nil {
		serverErr(w, s.Log, "acquire cache reclaim lease", err)
		return
	}
	if !got {
		conflict(w, "reclaim_in_progress", "another build-cache reclamation is running")
		return
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		_ = s.St.ReleaseReconcileLease(relCtx, "build-cache-reclaim", owner)
	}()

	// Refuse before writing an audit row when the engine cannot be read: an
	// outage is not a reclamation attempt.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	df, err := s.DK.DiskUsage(ctx)
	cancel()
	if err != nil {
		s.writeUnavailable(w, "the Docker engine could not be read; nothing was pruned", err)
		return
	}
	beforePlan := cache.BuildPlan(df, req.KeepStorageBytes, req.MaxBytes, 0)
	beforeBytes := int64(0)
	for _, rec := range df.BuildCache {
		beforeBytes += rec.Size
	}
	orgID, _, _ := s.orgFor(r)
	id, err := s.St.StartCacheReclaim(r.Context(), orgID, u.ID, u.Email,
		req.KeepStorageBytes, req.MaxBytes, beforeBytes,
		beforePlan.EligibleRecords, beforePlan.EligibleBytes, beforePlan.ProtectedInUse)
	if err != nil {
		serverErr(w, s.Log, "record cache reclaim", err)
		return
	}

	execCtx, execCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	res := cache.Execute(execCtx, s.DK, req.KeepStorageBytes, req.MaxBytes)
	execCancel()

	if err := s.St.FinishCacheReclaim(r.Context(), id, res.Status,
		res.BeforeBytes, res.AfterBytes, res.ReclaimedBytes, res.Error, res.Detail); err != nil {
		s.Log.Warn("finish cache reclaim record", "id", id, "error", err)
	}
	s.St.Audit(r.Context(), orgID, u.ID, "build_cache.reclaimed", "build_cache", "installation",
		map[string]any{
			"status": res.Status, "reclaimed_bytes": res.ReclaimedBytes,
			"before_bytes": res.BeforeBytes, "after_bytes": res.AfterBytes,
			"keep_storage_bytes": req.KeepStorageBytes, "max_bytes": req.MaxBytes,
			"eligible_records": res.EligibleRecords, "deleted_records": res.DeletedRecordCount,
			"volumes_intact": res.VolumesIntact, "containers_intact": res.ContainersIntact,
			"images_intact": res.ImagesIntact, "error": res.Error,
		}, clientIP(r))

	record, rerr := s.St.CacheReclaim(r.Context(), id)
	if rerr != nil {
		record = store.CacheReclaim{ID: id, Status: res.Status, Error: res.Error}
	}
	code := http.StatusOK
	if res.Status == cache.StatusFailed {
		code = http.StatusConflict
	}
	if res.Status == cache.StatusVerificationFailed {
		code = http.StatusConflict
	}
	writeJSON(w, code, map[string]any{
		"reclaim":  record,
		"result":   res,
		"executed": res.Executed,
		"verified": res.Status == cache.StatusSucceeded || res.Status == cache.StatusPartial,
		"error":    res.Error,
	})
}

// writeUnavailable answers a Docker dependency failure without inventing a
// result.
func (s *Server) writeUnavailable(w http.ResponseWriter, message string, err error) {
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"error": map[string]any{"code": "docker_unavailable", "message": message, "detail": reason},
	})
}
