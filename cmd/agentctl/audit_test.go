package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/config"
)

// The chain is shared by every test of the module, so an entry is altered
// only inside a transaction of the migration role that is rolled back.

func appendEntry(t *testing.T) audit.Record {
	t.Helper()
	var rec audit.Record
	err := pgx.BeginFunc(context.Background(), pool(t, config.EnvDatabaseURL), func(tx pgx.Tx) error {
		var err error
		rec, err = audit.NewStore(time.Now).Append(context.Background(), tx, audit.Entry{
			Tenant: unique("tenant"), Actor: "author-1", Action: "version.created",
			Refs: map[string]string{"agent": fixtureAgent},
		})
		return err
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	return rec
}

func TestAuditVerifyPrintsTheNumberOfEntriesVerified(t *testing.T) {
	rec := appendEntry(t)
	var stdout, stderr bytes.Buffer
	env := vars(map[string]string{config.EnvDatabaseURL: os.Getenv(config.EnvDatabaseURL)})

	if code := run([]string{"audit", "verify"}, env, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}

	var count int64
	if _, err := fmt.Sscanf(stdout.String(), "entries verified: %d\n", &count); err != nil {
		t.Fatalf("stdout = %q: %v", stdout.String(), err)
	}
	if count < rec.Seq {
		t.Errorf("%d entries verified, want at least the %d that precede and include the appended one", count, rec.Seq)
	}
}

func TestAuditVerifyReportsWhereAnAlteredChainBreaks(t *testing.T) {
	rec := appendEntry(t)
	ctx := context.Background()
	tx, err := pool(t, config.EnvMigrateDatabaseURL).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	tag, err := tx.Exec(ctx, `UPDATE audit.entries SET actor = 'someone-else' WHERE seq = $1`, rec.Seq)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("alter entry %d: %v, %d rows", rec.Seq, err, tag.RowsAffected())
	}
	var stdout, stderr bytes.Buffer

	code := verifyChain(ctx, tx, &stdout, &stderr)

	if code != exitFailure {
		t.Errorf("exit code = %d, want %d", code, exitFailure)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", stdout.String())
	}
	want := fmt.Sprintf("the chain breaks at entry %d: its hash does not match its content\nentries verified before it: %d\n", rec.Seq, rec.Seq-1)
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr %q does not hold %q", stderr.String(), want)
	}
}

func TestAuditVerifyDoesNotPrintTheDatabaseURL(t *testing.T) {
	const password = "password-that-must-not-be-printed"
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	closed := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	cases := map[string]struct {
		url  string
		code int
		want string
	}{
		"nothing listens at the address": {
			"postgres://verifier:" + password + "@" + closed + "/cursus?sslmode=disable",
			exitFailure, "cannot connect to the database named by " + config.EnvDatabaseURL,
		},
		"the value is not a connection string": {
			"postgres://verifier:" + password + "@127.0.0.1:port/cursus",
			exitUsage, config.EnvDatabaseURL + " is not a valid connection string",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := run([]string{"audit", "verify"}, vars(map[string]string{config.EnvDatabaseURL: tc.url}), &stdout, &stderr)

			if code != tc.code {
				t.Errorf("exit code = %d, want %d", code, tc.code)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr %q does not hold %q", stderr.String(), tc.want)
			}
			for _, secret := range []string{tc.url, password, "verifier"} {
				if strings.Contains(stderr.String(), secret) {
					t.Errorf("stderr %q holds %q", stderr.String(), secret)
				}
			}
		})
	}
}

func TestAuditVerifyDoesNotPrintThePasswordTheServerRefuses(t *testing.T) {
	const password = "password-that-must-not-be-printed"
	cfg := pool(t, config.EnvDatabaseURL).Config().ConnConfig
	url := fmt.Sprintf("postgres://%s:%s@%s/%s?sslmode=disable", cfg.User, password, net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port)), cfg.Database)
	var stdout, stderr bytes.Buffer

	code := run([]string{"audit", "verify"}, vars(map[string]string{config.EnvDatabaseURL: url}), &stdout, &stderr)

	if code != exitFailure || !strings.Contains(stderr.String(), "SQLSTATE 28P01") {
		t.Errorf("exit code = %d, stderr = %q, want the refusal of the server", code, stderr.String())
	}
	if strings.Contains(stderr.String(), password) || strings.Contains(stderr.String(), url) {
		t.Errorf("stderr %q holds the password", stderr.String())
	}
}

func TestAuditRefusesIncompleteInput(t *testing.T) {
	cases := map[string]struct {
		args []string
		want string
	}{
		"no subcommand":      {[]string{"audit"}, "usage: agentctl audit verify"},
		"another subcommand": {[]string{"audit", "list"}, "usage: agentctl audit verify"},
		"a stray argument":   {[]string{"audit", "verify", "extra"}, "extra"},
		"no database URL":    {[]string{"audit", "verify"}, config.EnvDatabaseURL + " is not set"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := run(tc.args, vars(nil), &stdout, &stderr)

			if code != exitUsage {
				t.Errorf("exit code = %d, want %d", code, exitUsage)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr %q does not hold %q", stderr.String(), tc.want)
			}
		})
	}
}
