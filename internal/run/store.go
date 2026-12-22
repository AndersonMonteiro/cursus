package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

const (
	contentInput         = "input"
	contentEndUser       = "end_user"
	contentModelResponse = "model_response"
	contentToolArguments = "tool_arguments"
	contentToolResult    = "tool_result"
	contentResult        = "result"
)

type runRow struct {
	ID        string
	Agent     string
	Hash      string
	Shape     string
	Kind      string
	Source    string
	ParentRun *string
	Depth     int32
	StartedBy string
	CreatedAt time.Time
	State     string
	Reason    *string
	Seq       int32
}

// The state of a run is its latest transition, since nothing in the control
// schema is updated (ADR-0006).
const runColumns = `
	SELECT r.id, r.agent, r.hash, r.shape, r.kind, r.source, r.parent_run, r.delegation_depth,
	       r.started_by, r.created_at, t.to_state, t.reason, t.seq
	  FROM control.runs r
	  JOIN LATERAL (SELECT to_state, reason, seq FROM control.run_transitions x
	                 WHERE (x.tenant, x.run) = (r.tenant, r.id)
	                 ORDER BY seq DESC LIMIT 1) t ON true`

func scanRun(row pgx.CollectableRow) (runRow, error) {
	var r runRow
	err := row.Scan(&r.ID, &r.Agent, &r.Hash, &r.Shape, &r.Kind, &r.Source, &r.ParentRun, &r.Depth,
		&r.StartedBy, &r.CreatedAt, &r.State, &r.Reason, &r.Seq)
	return r, err
}

func loadRun(ctx context.Context, q querier, tenant, id string) (runRow, bool, error) {
	rows, err := q.Query(ctx, runColumns+` WHERE r.tenant = $1 AND r.id = $2`, tenant, id)
	if err != nil {
		return runRow{}, false, fmt.Errorf("read the run: %w", err)
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanRun)
	if errors.Is(err, pgx.ErrNoRows) {
		return runRow{}, false, nil
	}
	if err != nil {
		return runRow{}, false, fmt.Errorf("read the run: %w", err)
	}
	return r, true, nil
}

func listRuns(ctx context.Context, q querier, tenant, agent, hash string) ([]runRow, error) {
	rows, err := q.Query(ctx, runColumns+` WHERE r.tenant = $1 AND r.agent = $2 AND r.hash = $3
		ORDER BY r.created_at, r.id`, tenant, agent, hash)
	if err != nil {
		return nil, fmt.Errorf("read the runs of the version: %w", err)
	}
	runs, err := pgx.CollectRows(rows, scanRun)
	if err != nil {
		return nil, fmt.Errorf("read the runs of the version: %w", err)
	}
	return runs, nil
}

type versionRow struct {
	Spec  []byte
	State string
}

func loadVersion(ctx context.Context, q querier, tenant, agent, hash string) (versionRow, bool, error) {
	var v versionRow
	err := q.QueryRow(ctx, `
		SELECT v.spec, t.to_state
		  FROM control.versions v
		  JOIN LATERAL (SELECT to_state FROM control.version_transitions x
		                 WHERE (x.tenant, x.agent, x.hash) = (v.tenant, v.agent, v.hash)
		                 ORDER BY seq DESC LIMIT 1) t ON true
		 WHERE v.tenant = $1 AND v.agent = $2 AND v.hash = $3`, tenant, agent, hash).Scan(&v.Spec, &v.State)
	if errors.Is(err, pgx.ErrNoRows) {
		return versionRow{}, false, nil
	}
	if err != nil {
		return versionRow{}, false, fmt.Errorf("read the version: %w", err)
	}
	return v, true, nil
}

// loadSpec returns the spec a run executes, which is the one of its version
// whatever state the version has reached since the run started.
func loadSpec(ctx context.Context, q querier, tenant string, r runRow) (*spec.Spec, error) {
	v, found, err := loadVersion(ctx, q, tenant, r.Agent, r.Hash)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("the version %s of run %s is not stored", r.Hash, r.ID)
	}
	s, err := spec.Decode(v.Spec)
	if err != nil {
		return nil, fmt.Errorf("stored spec of %s: %w", r.Hash, err)
	}
	return s, nil
}

// insertContent stores one piece of content with a salt of its own and
// returns the digest an audit entry may hold of it.
func insertContent(ctx context.Context, q querier, tenant, run, kind string, ordinal int64, content []byte) (string, error) {
	salt, err := newSalt()
	if err != nil {
		return "", err
	}
	if content == nil {
		content = []byte{}
	}
	_, err = q.Exec(ctx, `INSERT INTO control.run_content (tenant, run, kind, ordinal, salt, content)
		VALUES ($1, $2, $3, $4, $5, $6)`, tenant, run, kind, ordinal, salt, content)
	if err != nil {
		return "", fmt.Errorf("store the %s of the run: %w", kind, err)
	}
	return contentDigest(salt, content), nil
}

func loadContent(ctx context.Context, q querier, tenant, run, kind string, ordinal int64) ([]byte, bool, error) {
	var content []byte
	err := q.QueryRow(ctx, `SELECT content FROM control.run_content
		WHERE tenant = $1 AND run = $2 AND kind = $3 AND ordinal = $4`, tenant, run, kind, ordinal).Scan(&content)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read the %s of the run: %w", kind, err)
	}
	return content, true, nil
}

// endUserClaims returns nothing for a run started without claims, which is
// stored as the empty object: its run tokens carry no end_user (ADR-0011).
func endUserClaims(ctx context.Context, q querier, tenant, run string) (json.RawMessage, error) {
	stored, found, err := loadContent(ctx, q, tenant, run, contentEndUser, 0)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("the claims of the end user of run %s are not stored", run)
	}
	var claims map[string]json.RawMessage
	if err := json.Unmarshal(stored, &claims); err != nil {
		return nil, fmt.Errorf("the claims of the end user of run %s do not decode", run)
	}
	if len(claims) == 0 {
		return nil, nil
	}
	return stored, nil
}

func loadContents(ctx context.Context, q querier, tenant, run, kind string) (map[int64][]byte, error) {
	rows, err := q.Query(ctx, `SELECT ordinal, content FROM control.run_content
		WHERE tenant = $1 AND run = $2 AND kind = $3`, tenant, run, kind)
	if err != nil {
		return nil, fmt.Errorf("read the %s of the run: %w", kind, err)
	}
	out := map[int64][]byte{}
	var ordinal int64
	var content []byte
	_, err = pgx.ForEachRow(rows, []any{&ordinal, &content}, func() error {
		out[ordinal] = content
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the %s of the run: %w", kind, err)
	}
	return out, nil
}

// insertTransition reports false when the run already has a transition at
// seq, which is how a record that is written twice stays one.
func insertTransition(ctx context.Context, q querier, tenant, run string, seq int32, from *string, to string, reason *string, actor string, at time.Time) (bool, error) {
	tag, err := q.Exec(ctx, `INSERT INTO control.run_transitions (tenant, run, seq, from_state, to_state, reason, actor, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`, tenant, run, seq, from, to, reason, actor, at)
	if err != nil {
		return false, fmt.Errorf("store the transition of the run: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// transition reports false, and writes nothing, when the run is no longer in
// from. The audit entry is appended in the transaction of the row.
func (s *Store) transition(ctx context.Context, tx pgx.Tx, tenant string, r runRow, from, to string, reason *string, entry *audit.Entry) (bool, error) {
	if r.State != from {
		return false, nil
	}
	written, err := insertTransition(ctx, tx, tenant, r.ID, r.Seq+1, &from, to, reason, controlPlane, s.storedTime())
	if err != nil || !written {
		return false, err
	}
	if entry != nil {
		if _, err := s.audit.Append(ctx, tx, *entry); err != nil {
			return false, fmt.Errorf("record the transition of the run: %w", err)
		}
	}
	return true, nil
}

func endAction(state string) string {
	switch state {
	case StateCompleted:
		return actionCompleted
	case StateStopped:
		return actionStopped
	default:
		return actionFailed
	}
}

func endEntry(tenant string, r runRow, state string, reason *string, digests map[string]string) *audit.Entry {
	refs := map[string]string{"agent": r.Agent, "version": r.Hash, "run": r.ID}
	if reason != nil {
		refs["reason"] = *reason
	}
	return &audit.Entry{Tenant: tenant, Actor: controlPlane, Action: endAction(state), Refs: refs, Digests: digests}
}
