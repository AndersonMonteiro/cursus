// Package binding holds the bindings of an agent: the address of each tool
// and the reference to its secret, per set, kept outside the version as
// revisions that are never changed (ADR-0008).
package binding

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// MaxBodyBytes bounds the body of a binding, which holds one URL and one
// reference.
const MaxBodyBytes = 16 << 10

const (
	SetTest       = "test"
	SetProduction = "production"
)

const (
	actionSet     = "binding.set"
	actionRemoved = "binding.removed"
)

const uniqueViolation = "23505"

var secretRef = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,62}$`)

var roleOfSet = map[string]auth.Role{
	SetTest:       auth.RoleSpecAuthor,
	SetProduction: auth.RoleOwner,
}

type Store struct {
	pool   *pgxpool.Pool
	audit  audit.Appender
	now    func() time.Time
	logger *slog.Logger
}

func New(pool *pgxpool.Pool, appender audit.Appender, now func() time.Time, logger *slog.Logger) *Store {
	return &Store{pool: pool, audit: appender, now: now, logger: logger}
}

// Routes registers the endpoints on a mux that already authenticates. The
// role of a change depends on the set, so the handlers check it.
func (s *Store) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/agents/{agent}/bindings", s.list)
	mux.HandleFunc("PUT /v1/agents/{agent}/bindings/{set}/{tool}", s.put)
	mux.HandleFunc("DELETE /v1/agents/{agent}/bindings/{set}/{tool}", s.remove)
}

type putRequest struct {
	URL       *string `json:"url"`
	SecretRef *string `json:"secret_ref"`
}

type response struct {
	Agent     string    `json:"agent"`
	Set       string    `json:"set"`
	Tool      string    `json:"tool"`
	Revision  int32     `json:"revision"`
	Removed   bool      `json:"removed"`
	URL       *string   `json:"url,omitempty"`
	SecretRef *string   `json:"secret_ref,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
}

func toResponse(agent string, r revision) response {
	return response{
		Agent: agent, Set: r.Set, Tool: r.Tool, Revision: r.Revision, Removed: r.Removed,
		URL: r.URL, SecretRef: r.SecretRef, CreatedAt: r.CreatedAt.UTC(), CreatedBy: r.CreatedBy,
	}
}

func (s *Store) list(w http.ResponseWriter, req *http.Request) {
	c, err := claims(req)
	if err != nil {
		s.fail(w, req, err)
		return
	}
	agent := req.PathValue("agent")
	if found, err := agentExists(req.Context(), s.pool, c.Tenant, agent); err != nil {
		s.fail(w, req, err)
		return
	} else if !found {
		notFound("agent").write(w)
		return
	}
	current, err := currentRevisions(req.Context(), s.pool, c.Tenant, agent)
	if err != nil {
		s.fail(w, req, err)
		return
	}
	out := make([]response, 0, len(current))
	for _, r := range current {
		out = append(out, toResponse(agent, r))
	}
	writeJSON(w, http.StatusOK, map[string]any{"bindings": out})
}

// authorize answers the claims of a request that may change the set the path
// names, before anything is read.
func authorize(req *http.Request) (auth.Claims, error) {
	c, err := claims(req)
	if err != nil {
		return auth.Claims{}, err
	}
	role, ok := roleOfSet[req.PathValue("set")]
	if !ok {
		return auth.Claims{}, notFound("binding set")
	}
	if !c.HasAnyRole(role) {
		return auth.Claims{}, refuse(http.StatusForbidden, apierror.CodeForbidden, "role not permitted")
	}
	return c, nil
}

func (s *Store) put(w http.ResponseWriter, req *http.Request) {
	c, err := authorize(req)
	if err != nil {
		s.fail(w, req, err)
		return
	}
	var body putRequest
	if err := readJSON(w, req, &body); err != nil {
		s.fail(w, req, err)
		return
	}
	if body.URL == nil || body.SecretRef == nil {
		refuse(http.StatusBadRequest, apierror.CodeInvalidBody, "url and secret_ref are required").write(w)
		return
	}
	host, err := checkBinding(*body.URL, *body.SecretRef)
	if err != nil {
		s.fail(w, req, err)
		return
	}
	agent, set, tool := req.PathValue("agent"), req.PathValue("set"), req.PathValue("tool")

	var stored revision
	err = s.inTx(req.Context(), func(tx pgx.Tx) error {
		if found, err := agentExists(req.Context(), tx, c.Tenant, agent); err != nil {
			return err
		} else if !found {
			return notFound("agent")
		}
		if err := checkAgainstVersions(req.Context(), tx, c.Tenant, agent, tool, host); err != nil {
			return err
		}
		latest, found, err := latestRevision(req.Context(), tx, c.Tenant, agent, set, tool)
		if err != nil {
			return err
		}
		if found && !latest.Removed && *latest.URL == *body.URL && *latest.SecretRef == *body.SecretRef {
			stored = latest
			return errNoWrite
		}
		stored = revision{
			Set: set, Tool: tool, Revision: latest.Revision + 1,
			URL: body.URL, SecretRef: body.SecretRef, CreatedAt: s.storedTime(), CreatedBy: c.Subject,
		}
		if err := insertRevision(req.Context(), tx, c.Tenant, agent, stored); err != nil {
			return err
		}
		digests := map[string]string{"binding": digest(*body.URL, *body.SecretRef)}
		if found && !latest.Removed {
			digests["binding_previous"] = digest(*latest.URL, *latest.SecretRef)
		}
		return s.record(req.Context(), tx, c, actionSet, agent, stored, digests)
	})
	if err != nil {
		s.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, toResponse(agent, stored))
}

func (s *Store) remove(w http.ResponseWriter, req *http.Request) {
	c, err := authorize(req)
	if err != nil {
		s.fail(w, req, err)
		return
	}
	agent, set, tool := req.PathValue("agent"), req.PathValue("set"), req.PathValue("tool")

	var stored revision
	err = s.inTx(req.Context(), func(tx pgx.Tx) error {
		if found, err := agentExists(req.Context(), tx, c.Tenant, agent); err != nil {
			return err
		} else if !found {
			return notFound("agent")
		}
		latest, found, err := latestRevision(req.Context(), tx, c.Tenant, agent, set, tool)
		if err != nil {
			return err
		}
		if !found || latest.Removed {
			return notFound("binding")
		}
		stored = revision{
			Set: set, Tool: tool, Revision: latest.Revision + 1, Removed: true,
			CreatedAt: s.storedTime(), CreatedBy: c.Subject,
		}
		if err := insertRevision(req.Context(), tx, c.Tenant, agent, stored); err != nil {
			return err
		}
		return s.record(req.Context(), tx, c, actionRemoved, agent, stored,
			map[string]string{"binding_previous": digest(*latest.URL, *latest.SecretRef)})
	})
	if err != nil {
		s.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, toResponse(agent, stored))
}

// storedTime is the time of a revision as Postgres keeps it, so the answer
// to a write equals a later read.
func (s *Store) storedTime() time.Time {
	return s.now().UTC().Truncate(time.Microsecond)
}

func (s *Store) record(ctx context.Context, tx pgx.Tx, c auth.Claims, action, agent string, r revision, digests map[string]string) error {
	_, err := s.audit.Append(ctx, tx, audit.Entry{
		Tenant: c.Tenant,
		Actor:  c.Subject,
		Action: action,
		Refs: map[string]string{
			"agent": agent, "set": r.Set, "tool": r.Tool, "revision": strconv.Itoa(int(r.Revision)),
		},
		Digests: digests,
	})
	if err != nil {
		return fmt.Errorf("record the change of the binding: %w", err)
	}
	return nil
}

// checkBinding returns the host of a URL a binding may hold, or the refusal.
func checkBinding(address, ref string) (string, error) {
	invalid := func(message string) (string, error) {
		return "", refuse(http.StatusUnprocessableEntity, apierror.CodeInvalidBinding, message)
	}
	u, err := url.Parse(address)
	if err != nil {
		return invalid("url is not a URL")
	}
	if u.Scheme != "https" {
		return invalid("url must use https")
	}
	if u.User != nil {
		return invalid("url must carry no user information")
	}
	// A key pasted into either would be stored for good and shown by GET.
	if strings.ContainsAny(address, "?#") {
		return invalid("url must carry no query and no fragment")
	}
	host := u.Hostname()
	if host == "" {
		return invalid("url must name a host")
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return invalid("the host of url must be a name, not an address")
	}
	if !secretRef.MatchString(ref) {
		return invalid("secret_ref must match " + secretRef.String())
	}
	return host, nil
}

// checkAgainstVersions refuses a binding unless one version of the agent
// that is not retired declares the tool and lists the host.
func checkAgainstVersions(ctx context.Context, q querier, tenant, agent, tool, host string) error {
	specs, err := liveSpecs(ctx, q, tenant, agent)
	if err != nil {
		return err
	}
	declared := false
	for _, s := range specs {
		if _, ok := s.Tools[tool]; !ok {
			continue
		}
		declared = true
		if slices.Contains(s.Allowlists.Domains, host) {
			return nil
		}
	}
	if !declared {
		return refuse(http.StatusUnprocessableEntity, apierror.CodeInvalidBinding,
			"no version of the agent that is not retired declares the tool")
	}
	return refuse(http.StatusUnprocessableEntity, apierror.CodeInvalidBinding,
		"no version of the agent that is not retired and declares the tool lists the host of url")
}

// digest identifies the content of a binding in an audit entry, which holds
// neither the address nor the reference (ADR-0005).
func digest(address, ref string) string {
	var preimage []byte
	for _, field := range []string{address, ref} {
		preimage = fmt.Appendf(preimage, "%d:%s,", len(field), field)
	}
	sum := sha256.Sum256(preimage)
	return "sha256:" + hex.EncodeToString(sum[:])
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
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		refuse(http.StatusConflict, apierror.CodeConflict, "another request changed this resource first; read it and retry").write(w)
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

func (s *Store) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.pool, fn)
	if errors.Is(err, errNoWrite) {
		return nil
	}
	return err
}

// errNoWrite is returned by a transaction body that has nothing to commit,
// so pgx.BeginFunc rolls back.
var errNoWrite = errors.New("binding: nothing to write")

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type revision struct {
	Set       string
	Tool      string
	Revision  int32
	Removed   bool
	URL       *string
	SecretRef *string
	CreatedAt time.Time
	CreatedBy string
}

const revisionColumns = `binding_set, tool, revision, removed, url, secret_ref, created_at, created_by`

func scanRevision(row pgx.CollectableRow) (revision, error) {
	var r revision
	err := row.Scan(&r.Set, &r.Tool, &r.Revision, &r.Removed, &r.URL, &r.SecretRef, &r.CreatedAt, &r.CreatedBy)
	return r, err
}

func agentExists(ctx context.Context, q querier, tenant, agent string) (bool, error) {
	var found bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM control.agents WHERE tenant = $1 AND name = $2)`, tenant, agent).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("read the agent: %w", err)
	}
	return found, nil
}

// liveSpecs returns the spec of every version of the agent whose latest
// transition is not to retired (ADR-0006).
func liveSpecs(ctx context.Context, q querier, tenant, agent string) ([]*spec.Spec, error) {
	rows, err := q.Query(ctx, `
		SELECT v.hash, v.spec
		  FROM control.versions v
		  JOIN LATERAL (SELECT to_state FROM control.version_transitions x
		                 WHERE (x.tenant, x.agent, x.hash) = (v.tenant, v.agent, v.hash)
		                 ORDER BY seq DESC LIMIT 1) t ON true
		 WHERE v.tenant = $1 AND v.agent = $2 AND t.to_state <> 'retired'`, tenant, agent)
	if err != nil {
		return nil, fmt.Errorf("read the versions of the agent: %w", err)
	}
	type stored struct {
		hash string
		spec []byte
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stored, error) {
		var s stored
		err := row.Scan(&s.hash, &s.spec)
		return s, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the versions of the agent: %w", err)
	}
	specs := make([]*spec.Spec, 0, len(found))
	for _, f := range found {
		s, err := spec.Decode(f.spec)
		if err != nil {
			return nil, fmt.Errorf("stored spec of %s: %w", f.hash, err)
		}
		specs = append(specs, s)
	}
	return specs, nil
}

func latestRevision(ctx context.Context, q querier, tenant, agent, set, tool string) (revision, bool, error) {
	rows, err := q.Query(ctx, `SELECT `+revisionColumns+` FROM control.bindings
		WHERE tenant = $1 AND agent = $2 AND binding_set = $3 AND tool = $4
		ORDER BY revision DESC LIMIT 1`, tenant, agent, set, tool)
	if err != nil {
		return revision{}, false, fmt.Errorf("read the binding: %w", err)
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return revision{}, false, nil
	}
	if err != nil {
		return revision{}, false, fmt.Errorf("read the binding: %w", err)
	}
	return r, true, nil
}

// currentRevisions returns the latest revision of each binding of the agent
// that is not a removal, ordered by set and tool.
func currentRevisions(ctx context.Context, q querier, tenant, agent string) ([]revision, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (binding_set, tool) `+revisionColumns+` FROM control.bindings
		WHERE tenant = $1 AND agent = $2
		ORDER BY binding_set, tool, revision DESC`, tenant, agent)
	if err != nil {
		return nil, fmt.Errorf("read the bindings: %w", err)
	}
	latest, err := pgx.CollectRows(rows, scanRevision)
	if err != nil {
		return nil, fmt.Errorf("read the bindings: %w", err)
	}
	return slices.DeleteFunc(latest, func(r revision) bool { return r.Removed }), nil
}

func insertRevision(ctx context.Context, q querier, tenant, agent string, r revision) error {
	_, err := q.Exec(ctx, `INSERT INTO control.bindings
		(tenant, agent, binding_set, tool, revision, removed, url, secret_ref, created_at, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		tenant, agent, r.Set, r.Tool, r.Revision, r.Removed, r.URL, r.SecretRef, r.CreatedAt, r.CreatedBy)
	if err != nil {
		return fmt.Errorf("insert the revision of the binding: %w", err)
	}
	return nil
}
