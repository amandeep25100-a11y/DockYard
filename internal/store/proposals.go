package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/dockyard/dockyard/internal/proposals"
)

const proposalColumns = `id::text, project_id::text, deployment_id::text, service_id::text,
	symptom_code, root_cause_code, evidence_snapshot, proposed_change, scope, permission,
	status, approval_required, configuration_version, proposal_hash, created_at, expires_at,
	approved_at, approved_by::text, rejected_at, rejected_by::text, executed_at, verified_at,
	result, resolved_deployment_id::text, failure_id, remediation_id`

func scanProposal(row pgx.Row) (proposals.Proposal, error) {
	var p proposals.Proposal
	var evidence, change, result []byte
	err := row.Scan(&p.ID, &p.ProjectID, &p.DeploymentID, &p.ServiceID,
		&p.SymptomCode, &p.RootCauseCode, &evidence, &change, &p.Scope, &p.Permission,
		&p.Status, &p.ApprovalRequired, &p.ConfigurationVersion, &p.ProposalHash,
		&p.CreatedAt, &p.ExpiresAt, &p.ApprovedAt, &p.ApprovedBy, &p.RejectedAt,
		&p.RejectedBy, &p.ExecutedAt, &p.VerifiedAt, &result, &p.ResolvedDeploymentID,
		&p.FailureID, &p.RemediationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	p.EvidenceSnapshot, p.ProposedChange, p.Result = evidence, change, result
	return p, err
}

// InsertProposal stores a proposal. An identical open proposal for the same
// deployment is returned instead of duplicated, so a retried build cannot create
// two approval requests for one change.
func (s *Store) InsertProposal(ctx context.Context, p proposals.Proposal) (proposals.Proposal, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO repair_proposals (project_id, deployment_id, service_id, failure_id,
			remediation_id, symptom_code, root_cause_code, evidence_snapshot, proposed_change,
			scope, permission, status, approval_required, configuration_version, proposal_hash,
			expires_at, result)
		VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		ON CONFLICT (deployment_id, proposal_hash)
			WHERE status IN ('pending_approval','approved','queued','executing')
		DO UPDATE SET proposal_hash = repair_proposals.proposal_hash
		RETURNING `+proposalColumns,
		p.ProjectID, p.DeploymentID, p.ServiceID, p.FailureID, p.RemediationID,
		p.SymptomCode, p.RootCauseCode, []byte(p.EvidenceSnapshot), []byte(p.ProposedChange),
		p.Scope, p.Permission, p.Status, p.ApprovalRequired, p.ConfigurationVersion,
		p.ProposalHash, p.ExpiresAt, []byte(p.Result))
	return scanProposal(row)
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
		WHERE id=$1::uuid AND status='pending_approval'
		RETURNING `+proposalColumns, id, to, userID)
	p, err := scanProposal(row)
	if errors.Is(err, ErrNotFound) {
		return p, ErrConflict
	}
	return p, err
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

// ExpireProposals marks overdue pending proposals as expired. It is called by
// the worker's maintenance loop, so an abandoned approval does not stay open.
func (s *Store) ExpireProposals(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE repair_proposals SET status='expired'
		WHERE status='pending_approval' AND expires_at IS NOT NULL AND expires_at < now()`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
