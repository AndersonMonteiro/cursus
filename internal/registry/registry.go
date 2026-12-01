// Package registry stores agents and their versions and serves the endpoints
// that create a version in draft, revise its documents, read them, and
// suspend it (ADR-0006, ADR-0007).
package registry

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
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// MaxBodyBytes bounds every request body. Validating a tool schema costs
// time that grows with its nesting, so the bound is what keeps one request
// from holding the API.
const MaxBodyBytes = 1 << 20

const (
	actionCreated             = "version.created"
	actionThreatModelRevised  = "version.threat_model_revised"
	actionDesignRecordRevised = "version.design_record_revised"
	actionSuspended           = "version.suspended"
)

const uniqueViolation = "23505"

type Registry struct {
	pool      *pgxpool.Pool
	audit     audit.Appender
	validator spec.Validator
	now       func() time.Time
	logger    *slog.Logger
}

// New returns a registry over pool. Audit entries go through appender inside
// the registry's transactions; now is time.Now outside tests.
func New(pool *pgxpool.Pool, appender audit.Appender, validator spec.Validator, now func() time.Time, logger *slog.Logger) *Registry {
	return &Registry{pool: pool, audit: appender, validator: validator, now: now, logger: logger}
}

// Routes registers the endpoints on mux, which the caller places behind
// authentication. Paths that match nothing answer the JSON 404.
func (r *Registry) Routes(mux *http.ServeMux) {
	specAuthor := auth.RequireRole(auth.RoleSpecAuthor)
	owner := auth.RequireRole(auth.RoleOwner)

	mux.HandleFunc("GET /v1/spec/schema", r.schema)
	mux.HandleFunc("GET /v1/agents", r.listAgents)
	mux.HandleFunc("GET /v1/agents/{agent}", r.getAgent)
	mux.HandleFunc("GET /v1/agents/{agent}/versions", r.listVersions)
	mux.Handle("POST /v1/agents/{agent}/versions", specAuthor(http.HandlerFunc(r.createVersion)))
	mux.HandleFunc("GET /v1/agents/{agent}/versions/{hash}", r.getVersion)
	mux.Handle("PUT /v1/agents/{agent}/versions/{hash}/threat-model", specAuthor(http.HandlerFunc(r.putThreatModel)))
	mux.Handle("PUT /v1/agents/{agent}/versions/{hash}/design-record", specAuthor(http.HandlerFunc(r.putDesignRecord)))
	mux.Handle("POST /v1/agents/{agent}/versions/{hash}/suspend", owner(http.HandlerFunc(r.suspendVersion)))
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		apierror.Write(w, http.StatusNotFound, apierror.CodeNotFound, "no such path")
	})
}

// refusal is an error response not yet written.
type refusal struct {
	status  int
	code    string
	message string
	faults  []apierror.Fault
}

func (e *refusal) Error() string { return e.message }

func (e *refusal) write(w http.ResponseWriter) {
	apierror.WriteFaults(w, e.status, e.code, e.message, e.faults)
}

func refuse(status int, code, message string) *refusal {
	return &refusal{status: status, code: code, message: message}
}

func notFound(what string) *refusal {
	return refuse(http.StatusNotFound, apierror.CodeNotFound, what+" not found")
}

// documentRefused turns the error of a decode, a validation, or a coverage
// check into a 422 that carries every fault with its path.
func documentRefused(code, message string, err error) *refusal {
	var decodeErr *spec.DecodeError
	var validationErr *spec.ValidationError
	var faults []spec.Fault
	switch {
	case errors.As(err, &decodeErr):
		faults = decodeErr.Faults
	case errors.As(err, &validationErr):
		faults = validationErr.Faults
	default:
		return refuse(http.StatusUnprocessableEntity, code, message+": "+err.Error())
	}
	out := make([]apierror.Fault, len(faults))
	for i, f := range faults {
		out[i] = apierror.Fault{Path: f.Path, Message: f.Message}
	}
	return &refusal{status: http.StatusUnprocessableEntity, code: code, message: message, faults: out}
}

// fail answers a request whose error is a refusal, or a 500 with the error
// logged and not shown.
func (r *Registry) fail(w http.ResponseWriter, req *http.Request, err error) {
	var ref *refusal
	if errors.As(err, &ref) {
		ref.write(w)
		return
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		refuse(http.StatusConflict, apierror.CodeConflict, "another request changed this resource first; read it and retry").write(w)
		return
	}
	r.logger.ErrorContext(req.Context(), "request failed", "error", err.Error(), "method", req.Method, "path", req.URL.Path)
	apierror.Write(w, http.StatusInternalServerError, apierror.CodeInternal, "the request could not be completed")
}

// readJSON decodes one closed JSON object from the body, bounded by
// MaxBodyBytes.
func readJSON(w http.ResponseWriter, req *http.Request, v any) error {
	body := http.MaxBytesReader(w, req.Body, MaxBodyBytes)
	dec := json.NewDecoder(body)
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

// inTx runs fn in a transaction of the pool and commits unless fn returns an
// error or asks for a rollback by returning errNoWrite.
func (r *Registry) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, r.pool, fn)
	if errors.Is(err, errNoWrite) {
		return nil
	}
	return err
}

// errNoWrite is returned by a transaction body that read what it needed and
// has nothing to commit, so pgx.BeginFunc rolls back.
var errNoWrite = errors.New("registry: nothing to write")
