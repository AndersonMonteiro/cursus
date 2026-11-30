package audit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Querier is satisfied by a pool, a connection, and a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ChainError reports the first entry at which the chain does not verify.
type ChainError struct {
	Seq    int64
	Reason string
}

func (e *ChainError) Error() string {
	return fmt.Sprintf("audit: the chain breaks at entry %d: %s", e.Seq, e.Reason)
}

// Verify recomputes the chain from its first entry and returns how many
// entries it holds. The error is a *ChainError when an entry was altered or
// removed. Entries removed from the end are not detected (ADR-0005).
func Verify(ctx context.Context, q Querier) (int64, error) {
	rows, err := q.Query(ctx,
		`SELECT seq, chain_version, occurred_at, tenant, actor, action, refs, digests, prev_hash, hash
		   FROM audit.entries ORDER BY seq`)
	if err != nil {
		return 0, fmt.Errorf("audit: read the chain: %w", err)
	}

	var (
		rec      Record
		count    int64
		lastSeq  int64
		lastHash = genesisHash
	)
	scans := []any{
		&rec.Seq, &rec.ChainVersion, &rec.OccurredAt, &rec.Tenant, &rec.Actor, &rec.Action,
		&rec.Refs, &rec.Digests, &rec.PrevHash, &rec.Hash,
	}
	_, err = pgx.ForEachRow(rows, scans, func() error {
		switch {
		case rec.Seq != lastSeq+1:
			return &ChainError{Seq: rec.Seq, Reason: fmt.Sprintf("it follows entry %d, so entries are missing before it", lastSeq)}
		case rec.PrevHash != lastHash:
			return &ChainError{Seq: rec.Seq, Reason: "its prev_hash is not the hash of the entry before it"}
		case rec.ChainVersion != chainVersion:
			return &ChainError{Seq: rec.Seq, Reason: fmt.Sprintf("unknown chain version %d", rec.ChainVersion)}
		case rec.Hash != hashOf(rec):
			return &ChainError{Seq: rec.Seq, Reason: "its hash does not match its content"}
		}
		count++
		lastSeq, lastHash = rec.Seq, rec.Hash
		// The maps are reused by the next scan, which would keep a key that
		// the next row does not hold.
		rec.Refs, rec.Digests = nil, nil
		return nil
	})
	if err != nil {
		var chainErr *ChainError
		if errors.As(err, &chainErr) {
			return count, chainErr
		}
		return count, fmt.Errorf("audit: read the chain: %w", err)
	}
	return count, nil
}
