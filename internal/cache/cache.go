// Package cache reports Docker's build-cache accounting and performs a bounded,
// measured reclamation of unused cache.
//
// Ownership is the central limit. BuildKit does not record which project a
// cache record belongs to, and records are shared between builds. Dockyard
// therefore does not claim project-level isolation for cache. Reclamation is an
// installation-level operator action: unused records only, a required keep
// budget, and measurements taken before and after.
package cache

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/dockyard/dockyard/internal/docker"
)

// Status values of a reclamation run.
const (
	StatusSucceeded          = "succeeded"
	StatusPartial            = "partial"
	StatusVerificationFailed = "verification_failed"
	StatusFailed             = "failed"
)

// Inventory is a measurement of the engine's build cache. A field the engine
// did not report stays zero and is marked by Available or UnknownLastUsed, not
// presented as a real number.
type Inventory struct {
	Available        bool       `json:"available"`
	Error            string     `json:"error,omitempty"`
	CheckedAt        time.Time  `json:"checked_at"`
	Source           string     `json:"source"`
	TotalBytes       int64      `json:"total_bytes"`
	ReclaimableBytes int64      `json:"reclaimable_bytes"`
	Records          int        `json:"records"`
	InUseRecords     int        `json:"in_use_records"`
	SharedRecords    int        `json:"shared_records"`
	UnknownLastUsed  int        `json:"unknown_last_used_records"`
	OldestLastUsed   *time.Time `json:"oldest_last_used,omitempty"`
	NewestLastUsed   *time.Time `json:"newest_last_used,omitempty"`
}

// Measure reads the cache block of a /system/df response.
//
// TotalBytes is the sum of the record sizes the engine reported. Records can
// share layers, so this sum can be larger than the de-duplicated total that
// `docker system df` prints. Both numbers are honest; they measure different
// things, and the API labels this one as a sum.
func Measure(df *docker.DiskUsage) Inventory {
	inv := Inventory{
		Available: true,
		CheckedAt: time.Now().UTC(),
		Source:    "docker-engine:/system/df BuildCache",
	}
	if df == nil {
		inv.Available = false
		inv.Error = "the engine returned no disk usage document"
		return inv
	}
	for _, r := range df.BuildCache {
		inv.Records++
		inv.TotalBytes += r.Size
		if r.InUse {
			inv.InUseRecords++
		} else {
			inv.ReclaimableBytes += r.Size
		}
		if r.Shared {
			inv.SharedRecords++
		}
		if r.LastUsedAt == "" {
			inv.UnknownLastUsed++
			continue
		}
		last := r.LastUsed()
		if last.IsZero() {
			inv.UnknownLastUsed++
			continue
		}
		if inv.OldestLastUsed == nil || last.Before(*inv.OldestLastUsed) {
			v := last
			inv.OldestLastUsed = &v
		}
		if inv.NewestLastUsed == nil || last.After(*inv.NewestLastUsed) {
			v := last
			inv.NewestLastUsed = &v
		}
	}
	return inv
}

// Record is one cache record an operator can see in a plan.
type Record struct {
	ID          string     `json:"id"`
	Type        string     `json:"type"`
	Description string     `json:"description"`
	Size        int64      `json:"size"`
	LastUsed    *time.Time `json:"last_used,omitempty"`
	UsageCount  int        `json:"usage_count"`
}

// Plan is what a reclamation would consider. It changes nothing.
type Plan struct {
	// Ownership states, in the API, what Dockyard can and cannot prove.
	Ownership       string   `json:"ownership"`
	ProjectScoped   bool     `json:"project_scoped"`
	EligibleRecords int      `json:"eligible_records"`
	EligibleBytes   int64    `json:"eligible_bytes"`
	ProtectedInUse  int      `json:"protected_in_use_records"`
	KeepStorage     int64    `json:"keep_storage_bytes"`
	MaxReclaimBytes int64    `json:"max_reclaim_bytes"`
	Records         []Record `json:"records"`
	Truncated       bool     `json:"truncated"`
}

// OwnershipStatement is deliberately blunt: an operator must not read a
// per-project cache figure into a product that cannot produce one.
const OwnershipStatement = "BuildKit does not record project ownership for cache records. " +
	"Reclamation is an installation-level action over unused records; it does not target, " +
	"and cannot protect per project, individual builds."

// BuildPlan selects the cache records eligible for pruning.
//
// A record is eligible when the engine says it is not in use. Shared records are
// included only when they are unused; the engine keeps a shared record that any
// image, container or build still references. maxBytes bounds how much the
// operator asks to remove; keepStorage is passed to the engine so recently used
// cache survives even when it is not in use.
func BuildPlan(df *docker.DiskUsage, keepStorage, maxBytes int64, limit int) Plan {
	p := Plan{
		Ownership:     OwnershipStatement,
		ProjectScoped: false,
		KeepStorage:   keepStorage,
	}
	if maxBytes < 0 {
		maxBytes = 0
	}
	p.MaxReclaimBytes = maxBytes
	if df == nil {
		return p
	}
	eligible := make([]Record, 0, len(df.BuildCache))
	for _, r := range df.BuildCache {
		if r.InUse {
			p.ProtectedInUse++
			continue
		}
		var last *time.Time
		if !r.LastUsed().IsZero() {
			v := r.LastUsed()
			last = &v
		}
		eligible = append(eligible, Record{
			ID: r.ID, Type: r.Type, Description: r.Description,
			Size: r.Size, LastUsed: last, UsageCount: r.UsageCount,
		})
		p.EligibleBytes += r.Size
	}
	p.EligibleRecords = len(eligible)
	// Newest first: the engine keeps the most recently used cache first, so the
	// preview shows what a keep budget is most likely to preserve.
	sort.SliceStable(eligible, func(i, j int) bool {
		if eligible[i].LastUsed == nil {
			return false
		}
		if eligible[j].LastUsed == nil {
			return true
		}
		return eligible[i].LastUsed.After(*eligible[j].LastUsed)
	})
	if limit > 0 && len(eligible) > limit {
		p.Truncated = true
		eligible = eligible[:limit]
	}
	p.Records = eligible
	return p
}

// Engine is the part of the Docker client reclamation uses. It is an interface
// so the measurement and verification logic can be tested without a daemon.
type Engine interface {
	DiskUsage(ctx context.Context) (*docker.DiskUsage, error)
	PruneBuildCache(ctx context.Context, keepStorage int64, all bool) (*docker.BuildPruneReport, error)
}

// Result is the recorded outcome of one reclamation. ReclaimedBytes is measured
// from two real inventories, never copied from the engine's own report.
type Result struct {
	Executed             bool           `json:"executed"`
	Status               string         `json:"status"`
	Error                string         `json:"error,omitempty"`
	BeforeBytes          int64          `json:"before_bytes"`
	AfterBytes           int64          `json:"after_bytes"`
	ReclaimedBytes       int64          `json:"reclaimed_bytes"`
	EngineReportedBytes  uint64         `json:"engine_reported_bytes"`
	EligibleRecords      int            `json:"eligible_records"`
	EligibleBytes        int64          `json:"eligible_bytes"`
	ProtectedRecords     int            `json:"protected_records"`
	KeepStorageBytes     int64          `json:"keep_storage_bytes"`
	RequestedMaxBytes    int64          `json:"requested_max_bytes"`
	VolumesIntact        bool           `json:"volumes_intact"`
	ContainersIntact     bool           `json:"containers_intact"`
	ImagesIntact         bool           `json:"images_intact"`
	NoEligibleCache      bool           `json:"no_eligible_cache"`
	DeletedRecordCount   int            `json:"deleted_record_count"`
	Detail               map[string]any `json:"detail,omitempty"`
	BeforeInventoryError string         `json:"before_inventory_error,omitempty"`
	AfterInventoryError  string         `json:"after_inventory_error,omitempty"`
}

// Execute performs one bounded reclamation.
//
// Order: inventory → eligibility check → refuse when nothing is eligible →
// prune unused cache with the keep budget → inventory again → verify that every
// volume and container is still present and every image still exists. A failure
// at any step is recorded as a failure; it is never reported as reclaimed bytes.
func Execute(ctx context.Context, eng Engine, keepStorage, maxBytes int64) Result {
	res := Result{KeepStorageBytes: keepStorage, RequestedMaxBytes: maxBytes}
	before, err := eng.DiskUsage(ctx)
	if err != nil {
		res.Status = StatusFailed
		res.Error = "inventory before prune failed: " + err.Error()
		res.BeforeInventoryError = err.Error()
		return res
	}
	res.BeforeBytes = cacheBytes(before)
	inv := Measure(before)
	plan := BuildPlan(before, keepStorage, maxBytes, 0)
	res.EligibleRecords = plan.EligibleRecords
	res.EligibleBytes = plan.EligibleBytes
	res.ProtectedRecords = plan.ProtectedInUse
	if plan.EligibleRecords == 0 {
		res.Status = StatusSucceeded
		res.AfterBytes = res.BeforeBytes
		res.NoEligibleCache = true
		res.VolumesIntact, res.ContainersIntact, res.ImagesIntact = true, true, true
		res.Detail = map[string]any{
			"reason":          "the engine reports no unused cache record; nothing was pruned",
			"inventory_total": inv.TotalBytes,
		}
		return res
	}
	if keepStorage < 0 {
		res.Status = StatusFailed
		res.Error = "keep budget must not be negative"
		return res
	}
	report, err := eng.PruneBuildCache(ctx, keepStorage, false)
	if err != nil {
		res.Status = StatusFailed
		res.Error = "prune failed: " + err.Error()
		return res
	}
	res.Executed = true
	if report != nil {
		res.EngineReportedBytes = report.SpaceReclaimed
		res.DeletedRecordCount = len(report.CachesDeleted)
	}
	after, err := eng.DiskUsage(ctx)
	if err != nil {
		res.Status = StatusVerificationFailed
		res.Error = "inventory after prune failed, so the reclaimed bytes are not measured: " + err.Error()
		res.AfterInventoryError = err.Error()
		return res
	}
	res.AfterBytes = cacheBytes(after)
	res.ReclaimedBytes = res.BeforeBytes - res.AfterBytes
	if res.ReclaimedBytes < 0 {
		// The cache grew during the run (a concurrent build). Report zero
		// reclaimed rather than a nonsensical negative figure.
		res.ReclaimedBytes = 0
	}
	res.VolumesIntact = sameNames(before.Volumes, after.Volumes)
	res.ContainersIntact = sameContainerIDs(before.Containers, after.Containers)
	res.ImagesIntact = imagesPreserved(before.Images, after.Images)
	switch {
	case !res.VolumesIntact || !res.ContainersIntact || !res.ImagesIntact:
		res.Status = StatusVerificationFailed
		res.Error = "a resource that build-cache pruning must not touch changed"
	case maxBytes > 0 && res.ReclaimedBytes > maxBytes:
		res.Status = StatusPartial
		res.Error = fmt.Sprintf("the engine reclaimed %d bytes, more than the requested %d", res.ReclaimedBytes, maxBytes)
	default:
		res.Status = StatusSucceeded
	}
	if res.Detail == nil {
		res.Detail = map[string]any{}
	}
	res.Detail["keep_storage_bytes"] = keepStorage
	res.Detail["before_records"] = inv.Records
	res.Detail["after_records"] = Measure(after).Records
	return res
}

func cacheBytes(df *docker.DiskUsage) int64 {
	if df == nil {
		return 0
	}
	var total int64
	for _, r := range df.BuildCache {
		total += r.Size
	}
	return total
}

func sameNames(before, after []docker.VolumeInfo) bool {
	if len(before) != len(after) {
		return false
	}
	set := make(map[string]bool, len(before))
	for _, v := range before {
		set[v.Name] = true
	}
	for _, v := range after {
		if !set[v.Name] {
			return false
		}
	}
	return true
}

func sameContainerIDs(before, after []docker.ContainerSummary) bool {
	if len(before) != len(after) {
		return false
	}
	set := make(map[string]bool, len(before))
	for _, c := range before {
		set[c.ID] = true
	}
	for _, c := range after {
		if !set[c.ID] {
			return false
		}
	}
	return true
}

func imagesPreserved(before, after []docker.DiskImage) bool {
	present := make(map[string]bool, len(after))
	for _, i := range after {
		present[i.ID] = true
	}
	for _, i := range before {
		if !present[i.ID] {
			return false
		}
	}
	return true
}
