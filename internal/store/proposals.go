package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/dockyard/dockyard/internal/proposals"
)

const proposalColumns = `id::text, project_id::text, deployment_id::text, service_id::text,
	symptom_code, root_cause_code, evidence_snapshot, proposed_change, scope, permission,
	status, approval_required, configuration_version, proposal_hash, created_at, expires_at,
	approved_at, approved_by::text, rejected_at, rejected_by::text, executed_at, verified_at,
	result, resolved_deployment_id::text, failure_id, remediation_id,
	COALESCE(org_id::text,''), subject_type, subject_id, observed_fingerprint, preconditions,
	risk, execution_attempts, idempotency_key, last_error`

func scanProposal(row pgx.Row) (proposals.Proposal, error) {
	var p proposals.Proposal
	var evidence, change, result, preconditions []byte
	var deploymentID *string
	err := row.Scan(&p.ID, &p.ProjectID, &deploymentID, &p.ServiceID,
		&p.SymptomCode, &p.RootCauseCode, &evidence, &change, &p.Scope, &p.Permission,
		&p.Status, &p.ApprovalRequired, &p.ConfigurationVersion, &p.ProposalHash,
		&p.CreatedAt, &p.ExpiresAt, &p.ApprovedAt, &p.ApprovedBy, &p.RejectedAt,
		&p.RejectedBy, &p.ExecutedAt, &p.VerifiedAt, &result, &p.ResolvedDeploymentID,
		&p.FailureID, &p.RemediationID,
		&p.OrgID, &p.SubjectType, &p.SubjectID, &p.ObservedFingerprint, &preconditions,
		&p.Risk, &p.ExecutionAttempts, &p.IdempotencyKey, &p.LastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	if deploymentID != nil {
		p.DeploymentID = *deploymentID
	}
	p.EvidenceSnapshot, p.ProposedChange, p.Result = evidence, change, result
	p.Preconditions = preconditions
	return p, err
}

// proposalInsertSQL is shared by the deployment and infrastructure paths so a
// proposal can never be stored with a different shape than it is read with.
const proposalInsertSQL = `
	INSERT INTO repair_proposals (project_id, deployment_id, service_id, failure_id,
		remediation_id, symptom_code, root_cause_code, evidence_snapshot, proposed_change,
		scope, permission, status, approval_required, configuration_version, proposal_hash,
		expires_at, result, org_id, subject_type, subject_id, observed_fingerprint,
		preconditions, risk)
	VALUES ($1::uuid, NULLIF($2,'')::uuid, NULLIF($3,'')::uuid, $4, $5, $6, $7, $8, $9,
		$10, $11, $12, $13, $14, $15, $16, $17,
		COALESCE(NULLIF($18,'')::uuid, (SELECT org_id FROM projects WHERE id=$1::uuid)),
		$19, $20, $21, $22, $23)`

func (s *Store) insertProposalArgs(p proposals.Proposal) []any {
	pre := p.Preconditions
	if len(pre) == 0 {
		pre = []byte(`{}`)
	}
	return []any{
		p.ProjectID, p.DeploymentID, p.ServiceID, p.FailureID, p.RemediationID,
		p.SymptomCode, p.RootCauseCode, []byte(p.EvidenceSnapshot), []byte(p.ProposedChange),
		p.Scope, p.Permission, p.Status, p.ApprovalRequired, p.ConfigurationVersion,
		p.ProposalHash, p.ExpiresAt, []byte(p.Result), p.OrgID,
		p.SubjectType, p.SubjectID, p.ObservedFingerprint, []byte(pre), p.Risk,
	}
}

func (s *Store) InsertProposal(ctx context.Context, p proposals.Proposal) (proposals.Proposal, error) {
	row := s.pool.QueryRow(ctx, proposalInsertSQL+`
		ON CONFLICT (deployment_id, proposal_hash)
			WHERE status IN ('pending_approval','approved','queued','executing')
		DO UPDATE SET proposal_hash = repair_proposals.proposal_hash
		RETURNING `+proposalColumns, s.insertProposalArgs(p)...)
	return scanProposal(row)
}

// InsertInfrastructureProposal stores a proposal whose subject is not a
// deployment. The partial unique index on (subject_type, subject_id,
// proposal_hash) makes a repeated pass return the existing open proposal
// instead of creating a second approval request.
func (s *Store) InsertInfrastructureProposal(ctx context.Context, p proposals.Proposal) (proposals.Proposal, error) {
	row := s.pool.QueryRow(ctx, proposalInsertSQL+`
		ON CONFLICT DO NOTHING
		RETURNING `+proposalColumns, s.insertProposalArgs(p)...)
	prop, err := scanProposal(row)
	if errors.Is(err, ErrNotFound) {
		return s.openInfrastructureProposal(ctx, p.SubjectType, p.SubjectID, p.ProposalHash)
	}
	return prop, err
}

// openInfrastructureProposal returns the single open proposal for a subject and
// content hash.
func (s *Store) openInfrastructureProposal(ctx context.Context, subjectType, subjectID, hash string) (proposals.Proposal, error) {
	return scanProposal(s.pool.QueryRow(ctx, `SELECT `+proposalColumns+` FROM repair_proposals
		WHERE deployment_id IS NULL AND subject_type=$1 AND subject_id=$2 AND proposal_hash=$3
		  AND status IN ('pending_approval','approved','queued','executing')
		ORDER BY created_at DESC LIMIT 1`, subjectType, subjectID, hash))
}

// Proposal loads one proposal by id.
func (s *Store) Proposal(ctx context.Context, id string) (proposals.Proposal, error) {
	return scanProposal(s.pool.QueryRow(ctx,
		`SELECT `+proposalColumns+` FROM repair_proposals WHERE id=$1::uuid`, id))
}

// ProposalsForProject lists a project's proposals, newest first.
func (s *Store) ProposalsForProject(ctx context.Context, projectID string, limit int) ([]proposals.Proposal, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+proposalColumns+` FROM repair_proposals
		 WHERE project_id=$1::uuid ORDER BY created_at DESC LIMIT $2`,
		projectID, clamp(limit, 1, 200))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proposals.Proposal{}
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ProposalForRemediation returns the proposal an approval-required remediation
// is decided by. The legacy remediation endpoint uses it as an adapter, so it
// cannot decide anything on its own.
func (s *Store) ProposalForRemediation(ctx context.Context, remediationID int64) (proposals.Proposal, error) {
	return scanProposal(s.pool.QueryRow(ctx,
		`SELECT `+proposalColumns+` FROM repair_proposals
		 WHERE remediation_id=$1 ORDER BY created_at DESC LIMIT 1`, remediationID))
}

// ProposalsForDeployment lists the proposals of one deployment.
func (s *Store) ProposalsForDeployment(ctx context.Context, deploymentID string) ([]proposals.Proposal, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+proposalColumns+` FROM repair_proposals
		 WHERE deployment_id=$1::uuid ORDER BY created_at DESC`, deploymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proposals.Proposal{}
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DecideProposal records an approval or rejection exactly once. The conditional
// update is the concurrency guard: two simultaneous approvals cannot both win,
// and a second request gets ErrConflict instead of applying the change twice.
func (s *Store) DecideProposal(ctx context.Context, id string, to proposals.Status, userID string) (proposals.Proposal, error) {
	if to != proposals.Approved && to != proposals.Rejected {
		return proposals.Proposal{}, errors.New("a decision must be approved or rejected")
	}
	row := s.pool.QueryRow(ctx, `
		UPDATE repair_proposals SET
			status=$2,
			approved_at=CASE WHEN $2='approved' THEN now() ELSE approved_at END,
			approved_by=CASE WHEN $2='approved' THEN NULLIF($3,'')::uuid ELSE approved_by END,
			rejected_at=CASE WHEN $2='rejected' THEN now() ELSE rejected_at END,
			rejected_by=CASE WHEN $2='rejected' THEN NULLIF($3,'')::uuid ELSE rejected_by END
		WHERE id=$1::uuid AND status='pending_approval' AND approval_required
		  AND (expires_at IS NULL OR expires_at > now())
		RETURNING `+proposalColumns, id, to, userID)
	p, err := scanProposal(row)
	if errors.Is(err, ErrNotFound) {
		return p, ErrConflict
	}
	return p, err
}

// InfrastructureProposals lists a tenant's non-deployment proposals, newest
// first. Installation-level rows (org_id NULL) are not listed to a tenant.
func (s *Store) InfrastructureProposals(ctx context.Context, orgID string, limit int) ([]proposals.Proposal, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+proposalColumns+` FROM repair_proposals
		WHERE deployment_id IS NULL AND org_id = NULLIF($1,'')::uuid
		ORDER BY created_at DESC LIMIT $2`, orgID, clamp(limit, 1, 200))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proposals.Proposal{}
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ClaimProposalExecution is the only way an approved infrastructure proposal
// starts to execute. The conditional update is the concurrency guard and the
// staleness guard at the same time: the proposal must still be approved, still
// be unexpired, and its observed-state fingerprint must still match. Only one
// caller can win, and a second gets ErrConflict.
func (s *Store) ClaimProposalExecution(ctx context.Context, id, fingerprint string) (proposals.Proposal, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE repair_proposals SET
			status='executing',
			execution_attempts = execution_attempts + 1,
			executed_at = COALESCE(executed_at, now()),
			idempotency_key = COALESCE(NULLIF(idempotency_key,''), 'exec:' || id::text),
			last_error = ''
		WHERE id=$1::uuid AND status='approved' AND deployment_id IS NULL
		  AND observed_fingerprint=$2
		  AND (expires_at IS NULL OR expires_at > now())
		RETURNING `+proposalColumns, id, fingerprint)
	p, err := scanProposal(row)
	if errors.Is(err, ErrNotFound) {
		return p, ErrConflict
	}
	return p, err
}

// FinishProposalExecution records the verified outcome of an execution. A
// proposal that is not executing cannot be finished, so a retried request
// cannot overwrite a recorded result.
func (s *Store) FinishProposalExecution(ctx context.Context, id string, to proposals.Status, result any, lastError string) error {
	raw, _ := json.Marshal(result)
	tag, err := s.pool.Exec(ctx, `
		UPDATE repair_proposals SET status=$3, result=COALESCE($4::jsonb, result),
			verified_at=CASE WHEN $3='succeeded' THEN now() ELSE verified_at END,
			last_error=$5
		WHERE id=$1::uuid AND status=$2 AND deployment_id IS NULL`, id, proposals.Executing, to, raw, truncate(lastError, 2000))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

// AdvanceProposal moves a proposal along the state machine. The expected source
// status is part of the WHERE clause, so a stale caller cannot skip a state.
func (s *Store) AdvanceProposal(ctx context.Context, id string, from, to proposals.Status, result any, resolvedDeploymentID string) error {
	var raw []byte
	if result != nil {
		raw, _ = json.Marshal(result)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE repair_proposals SET
			status=$3,
			result=COALESCE($4::jsonb, result),
			executed_at=CASE WHEN $3 IN ('executing','succeeded','failed','verification_failed')
				THEN COALESCE(executed_at, now()) ELSE executed_at END,
			verified_at=CASE WHEN $3='succeeded' THEN now() ELSE verified_at END,
			resolved_deployment_id=COALESCE(NULLIF($5,'')::uuid, resolved_deployment_id)
		WHERE id=$1::uuid AND status=$2`, id, from, to, raw, resolvedDeploymentID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

// SettleProposalsForDeployment records the outcome of the deployment that was
// queued to verify a proposal. A proposal is only a success when that deployment
// actually serves traffic.
func (s *Store) SettleProposalsForDeployment(ctx context.Context, deploymentID string, ok bool, result any) (int64, error) {
	raw, _ := json.Marshal(result)
	status := "verification_failed"
	if ok {
		status = "succeeded"
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE repair_proposals SET status=$2, result=COALESCE($3::jsonb, result),
			verified_at=CASE WHEN $2='succeeded' THEN now() ELSE verified_at END
		WHERE resolved_deployment_id=$1::uuid AND status IN ('queued','executing')`,
		deploymentID, status, raw)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ExpireProposals marks overdue pending proposals as expired, writes one audit
// row per expiry and mirrors the decision onto the linked remediation history.
// The statement is idempotent: a second run finds nothing to expire. It is
// called by the worker's maintenance loop, so an abandoned approval does not
// stay open.
func (s *Store) ExpireProposals(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `
		WITH due AS (
			UPDATE repair_proposals
			   SET status='expired',
			       result = result || jsonb_build_object('expired_at', now())
			 WHERE status='pending_approval' AND expires_at IS NOT NULL AND expires_at < now()
			RETURNING id, project_id, remediation_id, proposal_hash
		), audited AS (
			INSERT INTO audit_logs (org_id, action, target_type, target_id, metadata)
			SELECT p.org_id, 'repair_proposal.expired', 'repair_proposal', d.id::text,
			       jsonb_build_object('proposal_hash', d.proposal_hash, 'reason', 'ttl_elapsed')
			  FROM due d JOIN projects p ON p.id=d.project_id
			RETURNING 1
		), synced AS (
			UPDATE remediations r SET status='expired'
			  FROM due d WHERE r.id=d.remediation_id AND r.status='proposed'
			RETURNING 1
		)
		SELECT count(*) FROM due`).Scan(&n)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// MarkRemediationDecision mirrors a proposal decision onto the remediation
// history row. It only moves a row that is still 'proposed', so it can never
// overwrite an automatic repair or a previous decision.
func (s *Store) MarkRemediationDecision(ctx context.Context, remediationID int64, status, userID string) error {
	if status != "applied" && status != "rejected" && status != "expired" {
		return fmt.Errorf("invalid remediation decision %q", status)
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE remediations SET status=$2,
			applied_at=CASE WHEN $2='applied' THEN COALESCE(applied_at, now()) ELSE applied_at END,
			decided_by=COALESCE(NULLIF($3,'')::uuid, decided_by)
		WHERE id=$1 AND status='proposed'`, remediationID, status, userID)
	return err
}
