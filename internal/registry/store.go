package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AndersonMonteiro/cursus/internal/lifecycle"
)

const (
	kindThreatModel  = "threat_model"
	kindDesignRecord = "design_record"
)

type agentRow struct {
	Name      string
	CreatedAt time.Time
	CreatedBy string
}

type documentRef struct {
	Digest   string
	Revision int32
}

type versionRow struct {
	Agent        string
	Hash         string
	Spec         json.RawMessage
	CreatedAt    time.Time
	CreatedBy    string
	Supersedes   *string
	ChangeReason *string
	State        lifecycle.State
	Seq          int32 // of the latest transition
	ThreatModel  documentRef
	DesignRecord documentRef
}

// Querier is satisfied by a pool and by a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// The state and the current documents are the latest rows of their tables,
// since nothing in the control schema is updated (ADR-0006).
const versionColumns = `
	SELECT v.agent, v.hash, v.spec, v.created_at, v.created_by, v.supersedes, v.change_reason,
	       t.to_state, t.seq, tm.digest, tm.revision, dr.digest, dr.revision
	  FROM control.versions v
	  JOIN LATERAL (SELECT to_state, seq FROM control.version_transitions x
	                 WHERE (x.tenant, x.agent, x.hash) = (v.tenant, v.agent, v.hash)
	                 ORDER BY seq DESC LIMIT 1) t ON true
	  JOIN LATERAL (SELECT digest, revision FROM control.version_documents d
	                 WHERE (d.tenant, d.agent, d.hash) = (v.tenant, v.agent, v.hash) AND d.kind = 'threat_model'
	                 ORDER BY revision DESC LIMIT 1) tm ON true
	  JOIN LATERAL (SELECT digest, revision FROM control.version_documents d
	                 WHERE (d.tenant, d.agent, d.hash) = (v.tenant, v.agent, v.hash) AND d.kind = 'design_record'
	                 ORDER BY revision DESC LIMIT 1) dr ON true`

func scanVersion(row pgx.CollectableRow) (versionRow, error) {
	var v versionRow
	var state string
	err := row.Scan(&v.Agent, &v.Hash, &v.Spec, &v.CreatedAt, &v.CreatedBy, &v.Supersedes, &v.ChangeReason,
		&state, &v.Seq, &v.ThreatModel.Digest, &v.ThreatModel.Revision, &v.DesignRecord.Digest, &v.DesignRecord.Revision)
	if err != nil {
		return v, err
	}
	if v.State, err = lifecycle.ParseState(state); err != nil {
		return v, fmt.Errorf("version %s: %w", v.Hash, err)
	}
	return v, nil
}

func loadVersion(ctx context.Context, q Querier, tenant, agent, hash string) (versionRow, bool, error) {
	rows, err := q.Query(ctx, versionColumns+` WHERE v.tenant = $1 AND v.agent = $2 AND v.hash = $3`, tenant, agent, hash)
	if err != nil {
		return versionRow{}, false, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, scanVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return versionRow{}, false, nil
	}
	return v, err == nil, err
}

func listVersionRows(ctx context.Context, q Querier, tenant, agent string) ([]versionRow, error) {
	rows, err := q.Query(ctx, versionColumns+` WHERE v.tenant = $1 AND v.agent = $2 ORDER BY v.created_at, v.hash`, tenant, agent)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanVersion)
}

func loadAgent(ctx context.Context, q Querier, tenant, name string) (agentRow, bool, error) {
	var a agentRow
	err := q.QueryRow(ctx, `SELECT name, created_at, created_by FROM control.agents WHERE tenant = $1 AND name = $2`, tenant, name).
		Scan(&a.Name, &a.CreatedAt, &a.CreatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentRow{}, false, nil
	}
	return a, err == nil, err
}

func listAgentRows(ctx context.Context, q Querier, tenant string) ([]agentRow, error) {
	rows, err := q.Query(ctx, `SELECT name, created_at, created_by FROM control.agents WHERE tenant = $1 ORDER BY name`, tenant)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (agentRow, error) {
		var a agentRow
		err := row.Scan(&a.Name, &a.CreatedAt, &a.CreatedBy)
		return a, err
	})
}

func versionExists(ctx context.Context, q Querier, tenant, agent, hash string) (bool, error) {
	var found bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM control.versions WHERE tenant = $1 AND agent = $2 AND hash = $3)`,
		tenant, agent, hash).Scan(&found)
	return found, err
}

func insertDocument(ctx context.Context, q Querier, tenant, agent, hash, kind string, revision int32,
	digest string, previous *string, content []byte, at time.Time, by string) error {
	_, err := q.Exec(ctx,
		`INSERT INTO control.version_documents
		   (tenant, agent, hash, kind, revision, digest, previous_digest, content, created_at, created_by)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		tenant, agent, hash, kind, revision, digest, previous, content, at, by)
	return err
}

func insertTransition(ctx context.Context, q Querier, tenant, agent, hash string, seq int32,
	from *lifecycle.State, to lifecycle.State, actor string, reason *string, at time.Time) error {
	_, err := q.Exec(ctx,
		`INSERT INTO control.version_transitions
		   (tenant, agent, hash, seq, from_state, to_state, actor, reason, occurred_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		tenant, agent, hash, seq, from, to, actor, reason, at)
	return err
}
