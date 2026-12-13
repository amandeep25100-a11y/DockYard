package docker

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Disk usage is read from GET /system/df. The endpoint is the engine's own
// accounting: Dockyard does not walk the filesystem or estimate sizes.
//
// The response mixes several resource kinds. Dockyard only reports them; it
// never uses this call to decide that a resource may be deleted.

// BuildCacheRecord is one BuildKit cache record. InUse and Shared come from the
// engine. A record that is in use is held by an image, a container or a running
// build, and must never be pruned.
type BuildCacheRecord struct {
	ID          string   `json:"ID"`
	Parents     []string `json:"Parents,omitempty"`
	Type        string   `json:"Type"`
	Description string   `json:"Description"`
	InUse       bool     `json:"InUse"`
	Shared      bool     `json:"Shared"`
	Size        int64    `json:"Size"`
	CreatedAt   string   `json:"CreatedAt"`
	LastUsedAt  string   `json:"LastUsedAt"`
	UsageCount  int      `json:"UsageCount"`
}

// LastUsed parses the engine timestamp. An unparsable or absent value is
// reported as a zero time, which callers must show as unknown, never as a
// recent use.
func (r BuildCacheRecord) LastUsed() time.Time {
	if r.LastUsedAt == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, r.LastUsedAt); err == nil {
		return t
	}
	return time.Time{}
}

// DiskImage is an image entry in /system/df. The engine reports Created as a
// Unix timestamp here, unlike /images/{id}/json, which uses a string.
type DiskImage struct {
	ID          string   `json:"Id"`
	RepoTags    []string `json:"RepoTags"`
	RepoDigests []string `json:"RepoDigests"`
	Size        int64    `json:"Size"`
	Created     int64    `json:"Created"`
}

// DiskUsage is the subset of GET /system/df that Dockyard reports. A section the
// engine did not include stays empty; it is not filled with zeros that would
// look like measurements.
type DiskUsage struct {
	LayersSize int64              `json:"LayersSize"`
	Images     []DiskImage        `json:"Images"`
	Containers []ContainerSummary `json:"Containers"`
	Volumes    []VolumeInfo       `json:"Volumes"`
	BuildCache []BuildCacheRecord `json:"BuildCache"`

	// BuilderSize is present on older engines and absent on newer ones. A zero
	// therefore means "not reported", and the cache total is computed from the
	// records instead.
	BuilderSize int64 `json:"BuilderSize"`
}

// DiskUsage reads the engine's disk accounting.
func (c *Client) DiskUsage(ctx context.Context) (*DiskUsage, error) {
	var out DiskUsage
	if err := c.do(ctx, http.MethodGet, "/system/df", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BuildPruneReport is the engine's answer to POST /build/prune.
type BuildPruneReport struct {
	CachesDeleted  []string `json:"CachesDeleted"`
	SpaceReclaimed uint64   `json:"SpaceReclaimed"`
}

// PruneBuildCache removes unused BuildKit cache records. `all=false` makes the
// engine keep every record that is in use; keepStorage asks it to keep at least
// that many bytes of the most recently used cache. It never removes images,
// containers or volumes.
//
// The caller must still measure the result: SpaceReclaimed is the engine's
// claim, and Dockyard compares /system/df before and after.
func (c *Client) PruneBuildCache(ctx context.Context, keepStorage int64, all bool) (*BuildPruneReport, error) {
	q := url.Values{}
	if keepStorage > 0 {
		q.Set("keep-storage", strconv.FormatInt(keepStorage, 10))
	}
	if all {
		q.Set("all", "1")
	}
	var out BuildPruneReport
	if err := c.do(ctx, http.MethodPost, "/build/prune?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
