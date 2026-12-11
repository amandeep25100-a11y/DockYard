package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// This file holds the two things key rotation needs from the database: counts
// of records per ciphertext key version (read without decrypting), and a
// bounded, resumable re-encryption pass.
//
// Rotation never loads every record at once, never overwrites a concurrent
// edit, and is safe to stop at any point: a record is either at the old
// version or the new one, both readable with the full keyring.

// SetPlatformSetting upserts a small operator-visible value.
func (s *Store) SetPlatformSetting(ctx context.Context, key, value string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO platform_settings (key, value) VALUES ($1,$2)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_at=now()`, key, value)
	return err
}

// PlatformSetting reads a value, returning ErrNotFound when it is unset.
func (s *Store) PlatformSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.pool.QueryRow(ctx, `SELECT value FROM platform_settings WHERE key=$1`, key).Scan(&v)
	if err == pgx.ErrNoRows {
		return "", ErrNotFound
	}
	return v, err
}

// SecretVersionCount is the number of records in one table that need one key
// version. Counting parses the envelope only; no plaintext is touched.
type SecretVersionCount struct {
	Table   string
	Version uint16
	Count   int64
}

// encryptedTable describes where ciphertext lives and how to rebuild the
// context string that binds it.
type encryptedTable struct {
	name    string
	query   string // id, owner id, context suffix, ciphertext
	update  string // new ciphertext, id, old ciphertext
	context func(owner, suffix string) string
}

var encryptedTables = []encryptedTable{
	{
		name:    "env_vars",
		query:   `SELECT id::text, project_id::text, key, value_enc FROM env_vars WHERE id > $1::uuid ORDER BY id LIMIT $2`,
		update:  `UPDATE env_vars SET value_enc=$1, updated_at=now() WHERE id=$2::uuid AND value_enc=$3`,
		context: func(owner, suffix string) string { return envContext(owner, suffix) },
	},
	{
		name:    "repository_connections",
		query:   `SELECT id::text, org_id::text, provider, token_enc FROM repository_connections WHERE id > $1::uuid ORDER BY id LIMIT $2`,
		update:  `UPDATE repository_connections SET token_enc=$1 WHERE id=$2::uuid AND token_enc=$3`,
		context: func(owner, suffix string) string { return suffix + ":" + owner },
	},
}

const noUUID = "00000000-0000-0000-0000-000000000000"

// SecretVersionBreakdown counts records per key version per table. It reads
// ciphertext envelopes only, so it is safe to run while Dockyard is serving.
func (s *Store) SecretVersionBreakdown(ctx context.Context) ([]SecretVersionCount, error) {
	if s.Box == nil {
		return nil, fmt.Errorf("store has no encryption keyring")
	}
	out := []SecretVersionCount{}
	for _, tbl := range encryptedTables {
		counts := map[uint16]int64{}
		last := noUUID
		for {
			rows, err := s.pool.Query(ctx, tbl.query, last, 500)
			if err != nil {
				return nil, err
			}
			n := 0
			for rows.Next() {
				var id, owner, suffix string
				var enc []byte
				if err := rows.Scan(&id, &owner, &suffix, &enc); err != nil {
					rows.Close()
					return nil, err
				}
				version, verr := s.Box.KeyVersion(enc)
				if verr != nil {
					rows.Close()
					return nil, fmt.Errorf("%s %s: %w", tbl.name, id, verr)
				}
				counts[version]++
				last = id
				n++
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, err
			}
			if n < 500 {
				break
			}
		}
		for version, count := range counts {
			out = append(out, SecretVersionCount{Table: tbl.name, Version: version, Count: count})
		}
	}
	return out, nil
}

// RotationResult reports one bounded pass.
type RotationResult struct {
	Rotated           int
	SkippedConcurrent int      // changed by another writer, so left alone
	Failed            []string // records that could not be read or verified
	Remaining         int64    // records still on another key version
}

// RotateSecrets re-encrypts every record that is not on the active key version.
// It processes at most batch records per page and can be called again after an
// interruption: already-migrated records are skipped by version.
//
// A record is updated with a compare-and-set on its old ciphertext, so a
// concurrent write by the API is never overwritten with a stale plaintext.
func (s *Store) RotateSecrets(ctx context.Context, batch int) (RotationResult, error) {
	res := RotationResult{}
	if s.Box == nil {
		return res, fmt.Errorf("store has no encryption keyring")
	}
	if batch <= 0 {
		batch = 200
	}
	target := s.Box.ActiveVersion()
	for _, tbl := range encryptedTables {
		last := noUUID
		for {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			rows, err := s.pool.Query(ctx, tbl.query, last, batch)
			if err != nil {
				return res, err
			}
			type row struct {
				id, owner, suffix string
				enc               []byte
			}
			page := []row{}
			for rows.Next() {
				var r row
				if err := rows.Scan(&r.id, &r.owner, &r.suffix, &r.enc); err != nil {
					rows.Close()
					return res, err
				}
				page = append(page, r)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return res, err
			}
			if len(page) == 0 {
				break
			}
			for _, r := range page {
				last = r.id
				ctxStr := tbl.context(r.owner, r.suffix)
				version, err := s.Box.KeyVersion(r.enc)
				if err != nil {
					res.Failed = append(res.Failed, fmt.Sprintf("%s %s: %v", tbl.name, r.id, err))
					continue
				}
				if version == target {
					continue
				}
				plain, err := s.Box.Decrypt(r.enc, ctxStr)
				if err != nil {
					// Never continue on a record we cannot authenticate: that
					// would hide a missing key or a corrupt row.
					res.Failed = append(res.Failed, fmt.Sprintf("%s %s (version %d): %v", tbl.name, r.id, version, err))
					continue
				}
				next, err := s.Box.Encrypt(plain, ctxStr)
				if err != nil {
					return res, err
				}
				// Verify before writing: a ciphertext that cannot be read back
				// must never replace a working record.
				check, err := s.Box.Decrypt(next, ctxStr)
				if err != nil || string(check) != string(plain) {
					res.Failed = append(res.Failed, fmt.Sprintf("%s %s: re-encrypted value did not verify", tbl.name, r.id))
					continue
				}
				tag, err := s.pool.Exec(ctx, tbl.update, next, r.id, r.enc)
				if err != nil {
					return res, err
				}
				if tag.RowsAffected() == 0 {
					res.SkippedConcurrent++
					continue
				}
				res.Rotated++
			}
			if len(page) < batch {
				break
			}
		}
	}
	counts, err := s.SecretVersionBreakdown(ctx)
	if err != nil {
		return res, err
	}
	for _, c := range counts {
		if c.Version != target {
			res.Remaining += c.Count
		}
	}
	return res, nil
}

// VerifySecrets decrypts every stored secret with the current keyring and
// reports the identifiers that fail. It never prints plaintext: an operator
// runs it before retiring a key and after restoring a backup.
func (s *Store) VerifySecrets(ctx context.Context) (int, []string, error) {
	if s.Box == nil {
		return 0, nil, fmt.Errorf("store has no encryption keyring")
	}
	checked := 0
	failed := []string{}
	for _, tbl := range encryptedTables {
		last := noUUID
		for {
			rows, err := s.pool.Query(ctx, tbl.query, last, 500)
			if err != nil {
				return checked, failed, err
			}
			n := 0
			for rows.Next() {
				var id, owner, suffix string
				var enc []byte
				if err := rows.Scan(&id, &owner, &suffix, &enc); err != nil {
					rows.Close()
					return checked, failed, err
				}
				checked++
				last = id
				n++
				if _, err := s.Box.Decrypt(enc, tbl.context(owner, suffix)); err != nil {
					failed = append(failed, fmt.Sprintf("%s %s: %v", tbl.name, id, err))
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return checked, failed, err
			}
			if n < 500 {
				break
			}
		}
	}
	return checked, failed, nil
}

// RecordsNeedingVersion counts records that still require one specific key
// version. It is what makes retiring a key safe.
func (s *Store) RecordsNeedingVersion(ctx context.Context, version uint16) (int64, error) {
	counts, err := s.SecretVersionBreakdown(ctx)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, c := range counts {
		if c.Version == version {
			total += c.Count
		}
	}
	return total, nil
}
