package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/config"
)

const auditUsage = "usage: agentctl audit verify\n\n" +
	"Recomputes the audit chain, reading the database named by " + config.EnvDatabaseURL + ".\n"

const connectTimeout = 10 * time.Second

func auditCommand(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "verify" {
		say(stderr, "%s", auditUsage)
		return exitUsage
	}
	flags := flag.NewFlagSet("agentctl audit verify", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { say(stderr, "%s", auditUsage) }
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	fail := func(code int, message string) int {
		say(stderr, "agentctl audit verify: %s\n", message)
		return code
	}
	if flags.NArg() > 0 {
		return fail(exitUsage, "unexpected argument "+flags.Arg(0))
	}
	databaseURL := getenv(config.EnvDatabaseURL)
	if databaseURL == "" {
		return fail(exitUsage, config.EnvDatabaseURL+" is not set")
	}

	// The errors of parsing and of connecting repeat parts of the connection
	// string, so neither is printed as it is.
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return fail(exitUsage, config.EnvDatabaseURL+" is not a valid connection string")
	}
	ctx := context.Background()
	connectCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(connectCtx, cfg)
	if err != nil {
		return fail(exitFailure, "cannot connect to the database named by "+config.EnvDatabaseURL+databaseCause(err))
	}
	defer conn.Close(ctx) //nolint:errcheck // the process is about to exit

	return verifyChain(ctx, conn, stdout, stderr)
}

// verifyChain takes the interface so that a test can run it inside a
// transaction that alters an entry and is rolled back.
func verifyChain(ctx context.Context, q audit.Querier, stdout, stderr io.Writer) int {
	count, err := audit.Verify(ctx, q)
	var chainErr *audit.ChainError
	switch {
	case errors.As(err, &chainErr):
		say(stderr, "agentctl audit verify: the chain breaks at entry %d: %s\n", chainErr.Seq, chainErr.Reason)
		say(stderr, "entries verified before it: %d\n", count)
		return exitFailure
	case err != nil:
		say(stderr, "agentctl audit verify: cannot read the audit log%s\n", databaseCause(err))
		return exitFailure
	}
	say(stdout, "entries verified: %d\n", count)
	return 0
}

// databaseCause keeps what the server answered or the network failure. Any
// other error may carry the connection string and is left out.
func databaseCause(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return ": " + pgErr.Message + " (SQLSTATE " + pgErr.Code + ")"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return ": " + opErr.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ": the database did not answer in time"
	}
	return ""
}
