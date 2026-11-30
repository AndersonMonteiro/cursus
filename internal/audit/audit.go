// Package audit appends entries to the hash chain of audit.entries and
// verifies it (ADR-0005).
package audit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// MaxIdentifierBytes bounds every string of an entry that is not a digest,
// which keeps a document out of the log.
const MaxIdentifierBytes = 256

var ErrInvalidEntry = errors.New("audit: invalid entry")

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Entry is what a caller records. Refs name what the entry is about by
// identifier, and Digests hold the hash of any content it refers to; the
// content itself is stored elsewhere.
type Entry struct {
	Tenant  string
	Actor   string
	Action  string
	Refs    map[string]string
	Digests map[string]string
}

// Record is an entry as stored, with its place in the chain.
type Record struct {
	Entry
	Seq          int64
	ChainVersion int
	OccurredAt   time.Time
	PrevHash     string
	Hash         string
}

// Appender is implemented by Store. Packages that record entries depend on
// it so that their tests can make an append fail.
type Appender interface {
	Append(ctx context.Context, tx pgx.Tx, e Entry) (Record, error)
}

type Store struct {
	now func() time.Time
}

// NewStore returns a store that stamps entries with now, which is time.Now
// outside tests.
func NewStore(now func() time.Time) *Store {
	return &Store{now: now}
}

// Any constant works, as long as every writer of audit.entries uses it.
const chainLockKey int64 = 0x6375727375730001

// Append adds the entry after the head of the chain, inside tx, so the entry
// commits or rolls back with the change it records. It holds the head until
// tx ends: a second append waits for the first transaction to finish.
//
// tx must run at READ COMMITTED. Under a snapshot taken before another
// append committed, the insert fails on a unique constraint.
func (s *Store) Append(ctx context.Context, tx pgx.Tx, e Entry) (Record, error) {
	if err := e.validate(); err != nil {
		return Record{}, err
	}

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, chainLockKey); err != nil {
		return Record{}, fmt.Errorf("audit: lock the head of the chain: %w", err)
	}

	rec := Record{
		Entry: Entry{
			Tenant:  e.Tenant,
			Actor:   e.Actor,
			Action:  e.Action,
			Refs:    cloneOrEmpty(e.Refs),
			Digests: cloneOrEmpty(e.Digests),
		},
		Seq:          1,
		ChainVersion: chainVersion,
		// Postgres keeps microseconds, and the hash must recompute from the
		// stored value.
		OccurredAt: s.now().UTC().Truncate(time.Microsecond),
		PrevHash:   genesisHash,
	}

	var headSeq int64
	var headHash string
	err := tx.QueryRow(ctx, `SELECT seq, hash FROM audit.entries ORDER BY seq DESC LIMIT 1`).Scan(&headSeq, &headHash)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return Record{}, fmt.Errorf("audit: read the head of the chain: %w", err)
	default:
		rec.Seq = headSeq + 1
		rec.PrevHash = headHash
	}
	rec.Hash = hashOf(rec)

	_, err = tx.Exec(ctx,
		`INSERT INTO audit.entries
		   (seq, chain_version, occurred_at, tenant, actor, action, refs, digests, prev_hash, hash)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		rec.Seq, rec.ChainVersion, rec.OccurredAt, rec.Tenant, rec.Actor, rec.Action,
		rec.Refs, rec.Digests, rec.PrevHash, rec.Hash)
	if err != nil {
		return Record{}, fmt.Errorf("audit: insert entry %d: %w", rec.Seq, err)
	}
	return rec, nil
}

func (e Entry) validate() error {
	fields := []struct{ name, value string }{
		{"tenant", e.Tenant}, {"actor", e.Actor}, {"action", e.Action},
	}
	for _, f := range fields {
		if err := checkIdentifier(f.value); err != nil {
			return fmt.Errorf("%w: %s %w", ErrInvalidEntry, f.name, err)
		}
	}
	for key, value := range e.Refs {
		if err := checkIdentifier(key); err != nil {
			return fmt.Errorf("%w: reference name %w", ErrInvalidEntry, err)
		}
		if err := checkIdentifier(value); err != nil {
			return fmt.Errorf("%w: reference %q %w", ErrInvalidEntry, key, err)
		}
	}
	for key, value := range e.Digests {
		if err := checkIdentifier(key); err != nil {
			return fmt.Errorf("%w: digest name %w", ErrInvalidEntry, err)
		}
		if !digestPattern.MatchString(value) {
			return fmt.Errorf("%w: digest %q is not sha256: followed by 64 hexadecimal digits", ErrInvalidEntry, key)
		}
	}
	return nil
}

func checkIdentifier(s string) error {
	switch {
	case s == "":
		return errors.New("is empty")
	case len(s) > MaxIdentifierBytes:
		return fmt.Errorf("is longer than %d bytes", MaxIdentifierBytes)
	// The JSON encoding of refs and digests replaces an invalid byte, so the
	// stored entry would no longer recompute to its hash.
	case !utf8.ValidString(s):
		return errors.New("is not valid UTF-8")
	}
	return nil
}

// A nil map would be stored as the JSON null.
func cloneOrEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return maps.Clone(m)
}
