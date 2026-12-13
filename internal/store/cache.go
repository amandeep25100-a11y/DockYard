package store

import (
	"context"
	"time"
)

// CacheReclaim is one build-cache reclamation attempt. It is written before the
// engine is touched and completed with the measured result, so an interrupted
// run is visible as 'running' rather than missing.
type CacheReclaim struct {
	ID                int64          `json:"id"`
	OrgID             string         `json:"org_id,omitempty"`
	ActorID           string         `json:"actor_id,omitempty"`
	ActorEmail        string         `json:"actor_email"`
	KeepStorageBytes  int64          `json:"keep_storage_bytes"`
	RequestedMaxBytes int64          `json:"requested_max_bytes"`
	BeforeBytes       int64          `json:"before_bytes"`
	AfterBytes        *int64         `json:"after_bytes,omitempty"`
	ReclaimedBytes    *int64         `json:"reclaimed_bytes,omitempty"`
	EligibleRecords   int            `json:"eligible_records"`
	EligibleBytes     int64          `json:"eligible_bytes"`
	ProtectedRecords  int            `json:"protected_records"`
	Status            string         `json:"status"`
	Error             string         `json:"error,omitempty"`
	Detail            map[string]any `json:"detail,omitempty"`
	StartedAt         time.Time      `json:"started_at"`
	FinishedAt        *time.Time     `json:"finished_at,omitempty"`
}

func (s *Store) StartCacheReclaim(ctx context.Context, orgID, actorID, actorEmail string,
	keepStorage, maxBytes, beforeBytes int64, eligibleRecords int, eligibleBytes int64, protected int) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO cache_reclaims (org_id, actor_id, actor_email, keep_storage_bytes,
			requested_max_bytes, before_bytes, eligible_records, eligible_bytes, protected_records, status)
		VALUES (NULLIF($1,'')::uuid, NULLIF($2,'')::uuid, $3, $4, $5, $6, $7, $8, $9, 'running')
		RETURNING id`,
		orgID, actorID, actorEmail, keepStorage, maxBytes, beforeBytes,
		eligibleRecords, eligibleBytes, protected).Scan(&id)
	return id, err
}

func (s *Store) FinishCacheReclaim(ctx context.Context, id int64, status string,
	beforeBytes, afterBytes, reclaimed int64, errMsg string, detail map[string]any) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE cache_reclaims SET status=$2, before_bytes=$3, after_bytes=$4,
			reclaimed_bytes=$5, error=$6, detail=$7, finished_at=now()
		WHERE id=$1`,
		id, status, beforeBytes, afterBytes, reclaimed, truncate(errMsg, 1000), detail)
	return err
}

const cacheReclaimColumns = `id, COALESCE(org_id::text,''), COALESCE(actor_id::text,''), actor_email,
	keep_storage_bytes, requested_max_bytes, before_bytes, after_bytes, reclaimed_bytes,
	eligible_records, eligible_bytes, protected_records, status, error, detail, started_at, finished_at`

func scanCacheReclaim(row interface {
	Scan(dest ...any) error
}) (CacheReclaim, error) {
	var c CacheReclaim
	err := row.Scan(&c.ID, &c.OrgID, &c.ActorID, &c.ActorEmail,
		&c.KeepStorageBytes, &c.RequestedMaxBytes, &c.BeforeBytes, &c.AfterBytes, &c.ReclaimedBytes,
		&c.EligibleRecords, &c.EligibleBytes, &c.ProtectedRecords, &c.Status, &c.Error, &c.Detail,
		&c.StartedAt, &c.FinishedAt)
	return c, err
}

// CacheReclaims returns the most recent reclamation attempts, newest first.
func (s *Store) CacheReclaims(ctx context.Context, limit int) ([]CacheReclaim, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+cacheReclaimColumns+` FROM cache_reclaims ORDER BY started_at DESC LIMIT $1`,
		clamp(limit, 1, 100))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CacheReclaim{}
	for rows.Next() {
		c, err := scanCacheReclaim(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CacheReclaim returns one attempt by id.
func (s *Store) CacheReclaim(ctx context.Context, id int64) (CacheReclaim, error) {
	c, err := scanCacheReclaim(s.pool.QueryRow(ctx,
		`SELECT `+cacheReclaimColumns+` FROM cache_reclaims WHERE id=$1`, id))
	if err != nil {
		return c, ErrNotFound
	}
	return c, nil
}
