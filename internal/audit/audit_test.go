package audit

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/config"
)

const insufficientPrivilege = "42501"

// The chain is shared by every test and by whatever the database already
// holds, and nothing can be deleted from it. The tests therefore assert on
// the entries they append and alter rows only inside a transaction of the
// migration role that is rolled back.

func pool(t *testing.T, env string) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(env)
	if url == "" {
		// A CI run that lost the variable would otherwise pass with every
		// database test skipped.
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not set in CI", env)
		}
		t.Skipf("%s is not set; run the tests with `make test`", env)
	}
	p, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatalf("%s: %v", env, err)
	}
	t.Cleanup(p.Close)
	return p
}

func appPool(t *testing.T) *pgxpool.Pool     { return pool(t, config.EnvDatabaseURL) }
func migratePool(t *testing.T) *pgxpool.Pool { return pool(t, config.EnvMigrateDatabaseURL) }

func testEntry(action string) Entry {
	return Entry{
		Tenant:  "tenant-a",
		Actor:   "user-1",
		Action:  action,
		Refs:    map[string]string{"agent": "fixture-agent"},
		Digests: map[string]string{"threat_model": "sha256:" + sixtyFour("ab")},
	}
}

func appendCommitted(t *testing.T, db *pgxpool.Pool, e Entry) Record {
	t.Helper()
	var rec Record
	err := pgx.BeginFunc(context.Background(), db, func(tx pgx.Tx) error {
		var err error
		rec, err = NewStore(time.Now).Append(context.Background(), tx, e)
		return err
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	return rec
}

// tamper runs change as the migration role, verifies inside the same
// transaction, and rolls back.
func tamper(t *testing.T, change string, args ...any) (int64, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := migratePool(t).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	tag, err := tx.Exec(ctx, change, args...)
	if err != nil {
		t.Fatalf("the migration role could not run %q: %v", change, err)
	}
	if tag.RowsAffected() == 0 {
		t.Fatalf("%q changed no row", change)
	}
	return Verify(ctx, tx)
}

func wantBreakAt(t *testing.T, err error, seq int64) {
	t.Helper()
	var chainErr *ChainError
	if !errors.As(err, &chainErr) {
		t.Fatalf("Verify returned %v, want a *ChainError", err)
	}
	if chainErr.Seq != seq {
		t.Errorf("the chain breaks at entry %d (%s), want entry %d", chainErr.Seq, chainErr.Reason, seq)
	}
}

func TestAppendedEntryIsStoredAndTheChainVerifies(t *testing.T) {
	app := appPool(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 29, 9, 30, 0, 123456789, time.UTC)

	var first, second Record
	err := pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
		store := NewStore(func() time.Time { return at })
		var err error
		if first, err = store.Append(ctx, tx, testEntry("version.created")); err != nil {
			return err
		}
		second, err = store.Append(ctx, tx, Entry{Tenant: "tenant-a", Actor: "user-1", Action: "version.suspended"})
		return err
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if second.Seq != first.Seq+1 || second.PrevHash != first.Hash {
		t.Errorf("the second entry (%d, prev %s) does not follow the first (%d, %s)",
			second.Seq, second.PrevHash, first.Seq, first.Hash)
	}

	var stored Record
	err = app.QueryRow(ctx,
		`SELECT seq, chain_version, occurred_at, tenant, actor, action, refs, digests, prev_hash, hash
		   FROM audit.entries WHERE hash = $1`, first.Hash).
		Scan(&stored.Seq, &stored.ChainVersion, &stored.OccurredAt, &stored.Tenant, &stored.Actor,
			&stored.Action, &stored.Refs, &stored.Digests, &stored.PrevHash, &stored.Hash)
	if err != nil {
		t.Fatalf("read the entry back: %v", err)
	}
	if !stored.OccurredAt.Equal(at.Truncate(time.Microsecond)) {
		t.Errorf("occurred_at = %s, want %s", stored.OccurredAt, at.Truncate(time.Microsecond))
	}
	if stored.Tenant != "tenant-a" || stored.Actor != "user-1" || stored.Action != "version.created" ||
		stored.Refs["agent"] != "fixture-agent" || stored.Digests["threat_model"] != "sha256:"+sixtyFour("ab") {
		t.Errorf("stored entry = %+v", stored)
	}
	if got := hashOf(stored); got != first.Hash {
		t.Errorf("the stored entry hashes to %s, the append returned %s", got, first.Hash)
	}

	count, err := Verify(ctx, app)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if count < second.Seq {
		t.Errorf("Verify counted %d entries, the head is at least %d", count, second.Seq)
	}
}

func TestEntryOfARolledBackTransactionIsNotInTheChain(t *testing.T) {
	app := appPool(t)
	ctx := context.Background()

	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	rec, err := NewStore(time.Now).Append(ctx, tx, testEntry("version.created"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	var found int
	if err := app.QueryRow(ctx, `SELECT count(*) FROM audit.entries WHERE hash = $1`, rec.Hash).Scan(&found); err != nil {
		t.Fatalf("count: %v", err)
	}
	if found != 0 {
		t.Error("the entry outlived the rollback of its transaction")
	}
}

func TestAppendRefusesAnEntryThatCarriesContent(t *testing.T) {
	app := appPool(t)
	ctx := context.Background()
	document := strings.Repeat("x", MaxIdentifierBytes+1)

	cases := map[string]func(*Entry){
		"empty tenant":            func(e *Entry) { e.Tenant = "" },
		"empty actor":             func(e *Entry) { e.Actor = "" },
		"empty action":            func(e *Entry) { e.Action = "" },
		"text in place of digest": func(e *Entry) { e.Digests["threat_model"] = "the model may be injected" },
		"digest in upper case":    func(e *Entry) { e.Digests["threat_model"] = "sha256:" + sixtyFour("AB") },
		"truncated digest":        func(e *Entry) { e.Digests["threat_model"] = "sha256:abab" },
		"document as a reference": func(e *Entry) { e.Refs["agent"] = document },
		"document as an action":   func(e *Entry) { e.Action = document },
		"document as a name":      func(e *Entry) { e.Refs[document] = "x" },
		"empty reference":         func(e *Entry) { e.Refs["agent"] = "" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			entry := testEntry("version.created")
			change(&entry)

			tx, err := app.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			if _, err := NewStore(time.Now).Append(ctx, tx, entry); !errors.Is(err, ErrInvalidEntry) {
				t.Errorf("Append returned %v, want ErrInvalidEntry", err)
			}
		})
	}
}

func TestApplicationRoleCannotChangeOrRemoveEntries(t *testing.T) {
	app := appPool(t)
	ctx := context.Background()
	rec := appendCommitted(t, app, testEntry("version.created"))

	statements := map[string]string{
		"update":   `UPDATE audit.entries SET action = 'version.retired' WHERE seq = $1`,
		"delete":   `DELETE FROM audit.entries WHERE seq = $1`,
		"truncate": `TRUNCATE audit.entries`,
	}
	for name, sql := range statements {
		t.Run(name, func(t *testing.T) {
			var args []any
			if strings.Contains(sql, "$1") {
				args = append(args, rec.Seq)
			}
			_, err := app.Exec(ctx, sql, args...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != insufficientPrivilege {
				t.Fatalf("%s as the application role returned %v, want SQLSTATE %s", name, err, insufficientPrivilege)
			}
		})
	}

	var action string
	if err := app.QueryRow(ctx, `SELECT action FROM audit.entries WHERE seq = $1`, rec.Seq).Scan(&action); err != nil {
		t.Fatalf("read the entry back: %v", err)
	}
	if action != "version.created" {
		t.Errorf("action = %q after the refused statements", action)
	}
}

func TestVerifyReportsTheEntryThatWasAltered(t *testing.T) {
	app := appPool(t)
	appendCommitted(t, app, testEntry("version.created"))
	target := appendCommitted(t, app, testEntry("version.created"))
	appendCommitted(t, app, testEntry("version.created"))

	columns := map[string]string{
		"action":  `UPDATE audit.entries SET action = 'version.retired' WHERE seq = $1`,
		"actor":   `UPDATE audit.entries SET actor = 'user-2' WHERE seq = $1`,
		"tenant":  `UPDATE audit.entries SET tenant = 'tenant-b' WHERE seq = $1`,
		"time":    `UPDATE audit.entries SET occurred_at = occurred_at - interval '1 day' WHERE seq = $1`,
		"refs":    `UPDATE audit.entries SET refs = '{"agent": "other-agent"}' WHERE seq = $1`,
		"digests": `UPDATE audit.entries SET digests = '{}' WHERE seq = $1`,
		"hash":    `UPDATE audit.entries SET hash = 'sha256:' || repeat('0f', 32) WHERE seq = $1`,
	}
	for name, sql := range columns {
		t.Run(name, func(t *testing.T) {
			_, err := tamper(t, sql, target.Seq)
			wantBreakAt(t, err, target.Seq)
		})
	}

	if _, err := Verify(context.Background(), app); err != nil {
		t.Errorf("the chain does not verify after the rollbacks: %v", err)
	}
}

func TestVerifyReportsTheSuccessorOfAnEntryRewrittenWithItsHash(t *testing.T) {
	app := appPool(t)
	target := appendCommitted(t, app, testEntry("version.created"))
	appendCommitted(t, app, testEntry("version.created"))

	forged := target
	forged.Action = "version.retired"
	_, err := tamper(t, `UPDATE audit.entries SET action = $2, hash = $3 WHERE seq = $1`,
		target.Seq, forged.Action, hashOf(forged))
	wantBreakAt(t, err, target.Seq+1)
}

func TestVerifyReportsTheEntryAfterARemovedOne(t *testing.T) {
	app := appPool(t)
	target := appendCommitted(t, app, testEntry("version.created"))
	appendCommitted(t, app, testEntry("version.created"))

	_, err := tamper(t, `DELETE FROM audit.entries WHERE seq = $1`, target.Seq)
	wantBreakAt(t, err, target.Seq+1)
}

// The known limit of ADR-0005: nothing in the chain shows that it once
// continued.
func TestVerifyDoesNotSeeEntriesRemovedFromTheEnd(t *testing.T) {
	app := appPool(t)
	kept := appendCommitted(t, app, testEntry("version.created"))
	appendCommitted(t, app, testEntry("version.created"))

	count, err := tamper(t, `DELETE FROM audit.entries WHERE seq > $1`, kept.Seq)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if count != kept.Seq {
		t.Errorf("Verify counted %d entries, want %d", count, kept.Seq)
	}
}

func TestConcurrentAppendsFormOneChain(t *testing.T) {
	app := appPool(t)
	ctx := context.Background()
	const writers = 24

	records := make([]Record, writers)
	errs := make([]error, writers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
				var err error
				records[i], err = NewStore(time.Now).Append(ctx, tx, testEntry("version.created"))
				return err
			})
		}()
	}
	close(start)
	wg.Wait()

	seqs := map[int64]bool{}
	predecessors := map[string]bool{}
	for i, rec := range records {
		if errs[i] != nil {
			t.Fatalf("writer %d: %v", i, errs[i])
		}
		if seqs[rec.Seq] {
			t.Errorf("two entries hold position %d", rec.Seq)
		}
		if predecessors[rec.PrevHash] {
			t.Errorf("entry %s has two successors", rec.PrevHash)
		}
		seqs[rec.Seq] = true
		predecessors[rec.PrevHash] = true
	}

	var forks int
	err := app.QueryRow(ctx,
		`SELECT count(*) FROM (SELECT prev_hash FROM audit.entries GROUP BY prev_hash HAVING count(*) > 1) AS forked`).
		Scan(&forks)
	if err != nil {
		t.Fatalf("count forks: %v", err)
	}
	if forks != 0 {
		t.Errorf("%d entries have more than one successor", forks)
	}
	if _, err := Verify(ctx, app); err != nil {
		t.Errorf("Verify after concurrent appends: %v", err)
	}
}

func TestAppendWaitsForTheTransactionThatHoldsTheHead(t *testing.T) {
	app := appPool(t)
	ctx := context.Background()

	holder, err := app.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck
	first, err := NewStore(time.Now).Append(ctx, holder, testEntry("version.created"))
	if err != nil {
		t.Fatalf("append: %v", err)
	}

	type result struct {
		rec Record
		err error
	}
	waiting := make(chan result, 1)
	go func() {
		var res result
		res.err = pgx.BeginFunc(ctx, app, func(tx pgx.Tx) error {
			var err error
			res.rec, err = NewStore(time.Now).Append(ctx, tx, testEntry("version.created"))
			return err
		})
		waiting <- res
	}()

	select {
	case res := <-waiting:
		t.Fatalf("an append finished (entry %d, error %v) while entry %d was uncommitted", res.rec.Seq, res.err, first.Seq)
	case <-time.After(300 * time.Millisecond):
	}

	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	select {
	case res := <-waiting:
		if res.err != nil {
			t.Fatalf("the waiting append: %v", res.err)
		}
		if res.rec.PrevHash != first.Hash {
			t.Errorf("the waiting entry follows %s, want %s", res.rec.PrevHash, first.Hash)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting append did not finish after the commit")
	}
}

func TestAppendUnderAnOlderSnapshotFailsInsteadOfForking(t *testing.T) {
	app := appPool(t)
	ctx := context.Background()

	stale, err := app.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer stale.Rollback(ctx) //nolint:errcheck
	var head int64
	if err := stale.QueryRow(ctx, `SELECT coalesce(max(seq), 0) FROM audit.entries`).Scan(&head); err != nil {
		t.Fatalf("take the snapshot: %v", err)
	}

	appendCommitted(t, app, testEntry("version.created"))

	if rec, err := NewStore(time.Now).Append(ctx, stale, testEntry("version.created")); err == nil {
		t.Fatalf("entry %d was appended from a snapshot whose head was %d", rec.Seq, head)
	}
}
