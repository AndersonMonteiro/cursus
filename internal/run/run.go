// Package run holds the record of runs, the endpoints that start and show
// them, the decision function of the loop, and what each step of the loop
// does (ADR-0009). The workflow that drives it is in internal/temporal/runtime.
package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/lifecycle"
)

// MaxBodyBytes bounds the body that starts a run: its input and the claims
// of the end user.
const MaxBodyBytes = 256 << 10

const (
	StateAccepted  = "accepted"
	StateRunning   = "running"
	StateCompleted = "completed"
	StateStopped   = "stopped"
	StateFailed    = "failed"
)

// The reasons of a run that stopped, then of one that failed.
const (
	ReasonMaxSteps = "max_steps"
	ReasonMaxCost  = "max_cost"

	ReasonModelRefusal    = "model_refusal"
	ReasonModelError      = "model_error"
	ReasonOutputTruncated = "output_truncated"
	ReasonNotStarted      = "not_started"
	ReasonInternal        = "internal"
)

const (
	shapeTask      = "task"
	kindEvaluation = "evaluation"
	sourceAPI      = "api"

	// An evaluation run always uses the test bindings (ADR-0001).
	bindingSetTest = "test"

	stepToolCall = "tool_call"
	stepAnswer   = "answer"
)

const (
	actionStarted     = "run.started"
	actionToolCalled  = "run.tool_called"
	actionToolRefused = "run.tool_refused"
	actionCompleted   = "run.completed"
	actionStopped     = "run.stopped"
	actionFailed      = "run.failed"
)

func terminal(state string) bool {
	return state == StateCompleted || state == StateStopped || state == StateFailed
}

// Store reads and writes the records of runs.
type Store struct {
	pool   *pgxpool.Pool
	audit  audit.Appender
	now    func() time.Time
	logger *slog.Logger
}

func New(pool *pgxpool.Pool, appender audit.Appender, now func() time.Time, logger *slog.Logger) *Store {
	return &Store{pool: pool, audit: appender, now: now, logger: logger}
}

// storedTime is the time as Postgres keeps it, so what a write answers
// equals what a later read answers.
func (s *Store) storedTime() time.Time {
	return s.now().UTC().Truncate(time.Microsecond)
}

// controlPlane is the actor of what the worker records: no subject of the
// API asked for it.
var controlPlane = lifecycle.ControlPlane{}.Name()

func (s *Store) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.pool, fn)
	if errors.Is(err, errNoWrite) {
		return nil
	}
	return err
}

// errNoWrite is returned by a transaction body that has nothing to commit,
// so pgx.BeginFunc rolls back.
var errNoWrite = errors.New("run: nothing to write")

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type refusal struct {
	status  int
	code    string
	message string
}

func (e *refusal) Error() string { return e.message }

func (e *refusal) write(w http.ResponseWriter) {
	apierror.Write(w, e.status, e.code, e.message)
}

func refuse(status int, code, message string) *refusal {
	return &refusal{status: status, code: code, message: message}
}

func notFound(what string) *refusal {
	return refuse(http.StatusNotFound, apierror.CodeNotFound, what+" not found")
}

func (s *Store) fail(w http.ResponseWriter, req *http.Request, err error) {
	var ref *refusal
	if errors.As(err, &ref) {
		ref.write(w)
		return
	}
	s.logger.ErrorContext(req.Context(), "request failed", "error", err.Error(), "method", req.Method, "path", req.URL.Path)
	apierror.Write(w, http.StatusInternalServerError, apierror.CodeInternal, "the request could not be completed")
}

func readJSON(w http.ResponseWriter, req *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, MaxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return refuse(http.StatusRequestEntityTooLarge, apierror.CodeInvalidBody,
				fmt.Sprintf("the body is larger than %d bytes", MaxBodyBytes))
		}
		return refuse(http.StatusBadRequest, apierror.CodeInvalidBody, "the body is not the expected JSON object: "+err.Error())
	}
	if _, err := dec.Token(); err != io.EOF {
		return refuse(http.StatusBadRequest, apierror.CodeInvalidBody, "the body holds more than one JSON value")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func claims(req *http.Request) (auth.Claims, error) {
	c, ok := auth.ClaimsFromContext(req.Context())
	if !ok {
		return auth.Claims{}, refuse(http.StatusUnauthorized, apierror.CodeUnauthenticated, "missing or invalid token")
	}
	return c, nil
}
