package run

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/config"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// Nothing in the control schema or the audit log can be deleted, so every
// test works in a tenant and on agents of its own and asserts on those.

func databaseURL(t *testing.T, env string) string {
	t.Helper()
	url := os.Getenv(env)
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not set in CI", env)
		}
		t.Skipf("%s is not set; run the tests with `make test`", env)
	}
	return url
}

func pool(t *testing.T, env string) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), databaseURL(t, env))
	if err != nil {
		t.Fatalf("%s: %v", env, err)
	}
	t.Cleanup(p.Close)
	return p
}

// tokenVerifier reads claims out of the token itself, written as
// tenant|subject|role,role.
type tokenVerifier struct{}

func (tokenVerifier) Verify(_ context.Context, token string) (auth.Claims, error) {
	parts := strings.Split(token, "|")
	if len(parts) != 3 {
		return auth.Claims{}, errors.New("not a test token")
	}
	c := auth.Claims{Subject: parts[1], Tenant: parts[0]}
	for _, r := range strings.Split(parts[2], ",") {
		if r != "" {
			c.Roles = append(c.Roles, auth.Role(r))
		}
	}
	return c, nil
}

func token(tenant, subject string, roles ...string) string {
	return tenant + "|" + subject + "|" + strings.Join(roles, ",")
}

type failingAppender struct{}

func (failingAppender) Append(context.Context, pgx.Tx, audit.Entry) (audit.Record, error) {
	return audit.Record{}, errors.New("the audit store is unavailable")
}

// recordingStarter stands for the engine. before runs ahead of the answer
// of a start, with the tenant and the run.
type recordingStarter struct {
	mu      sync.Mutex
	started [][2]string
	err     error
	before  func(tenant, run string)
}

func (s *recordingStarter) Start(_ context.Context, tenant, run string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, [2]string{tenant, run})
	if s.before != nil {
		s.before(tenant, run)
	}
	return s.err
}

type server struct {
	t       *testing.T
	handler http.Handler
	app     *pgxpool.Pool
	migrate *pgxpool.Pool
	starter *recordingStarter
	tenant  string
	client  string
}

func newServer(t *testing.T, appender audit.Appender) *server {
	t.Helper()
	app, migrate := pool(t, config.EnvDatabaseURL), pool(t, config.EnvMigrateDatabaseURL)
	if appender == nil {
		appender = audit.NewStore(time.Now)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// A clock finer than the microseconds Postgres keeps, wherever the tests
	// run: a run is answered as it is stored.
	now := func() time.Time { return time.Now().Truncate(time.Microsecond).Add(123 * time.Nanosecond) }
	starter := &recordingStarter{}
	mux := http.NewServeMux()
	NewAPI(New(app, appender, now, logger), starter, time.Second).Routes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		apierror.Write(w, http.StatusNotFound, apierror.CodeNotFound, "no such path")
	})
	tenant := unique("tenant")
	return &server{
		t:       t,
		handler: auth.Authenticate(tokenVerifier{}, logger)(mux),
		app:     app,
		migrate: migrate,
		starter: starter,
		tenant:  tenant,
		client:  token(tenant, "billing-service", "client_service"),
	}
}

func unique(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

type body map[string]any

func (s *server) do(method, path, tok string, payload any) *httptest.ResponseRecorder {
	s.t.Helper()
	var reader io.Reader
	switch p := payload.(type) {
	case nil:
	case string:
		reader = strings.NewReader(p)
	default:
		data, err := json.Marshal(p)
		if err != nil {
			s.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, path, reader)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return v
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func wantError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) errorBody {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body.String())
	}
	e := decode[errorBody](t, rec)
	if e.Error.Code != code {
		t.Fatalf("code = %q, want %q; body %s", e.Error.Code, code, rec.Body.String())
	}
	return e
}

const specTemplate = `{
  "format": "cursus.agent/v1",
  "name": "",
  "task": {"description": "Answers questions about orders.", "success_criterion": "The answer states the status of the order."},
  "instructions": "Look the order up before answering.",
  "run": {"shape": "task"},
  "model": {"provider": "example", "id": "example-model-2026-01-01", "parameters": {}},
  "risk_tier": "low",
  "untrusted_inputs": [],
  "budgets": {"max_steps": 6, "max_cost": {"amount": 200, "currency": "USD"}},
  "tools": {},
  "allowlists": {"domains": []},
  "policies": {"approval": {}, "sensitive_operations": {}},
  "guardrails": {"input": [], "output": []},
  "memory": {}
}`

// placeVersion stores a version in draft with the migration role, as
// creation would, and returns the name of its agent and its hash.
func (s *server) placeVersion(t *testing.T, tenant, shape string) (string, string) {
	t.Helper()
	agent := unique("agent")
	var doc map[string]any
	if err := json.Unmarshal([]byte(specTemplate), &doc); err != nil {
		t.Fatal(err)
	}
	doc["name"] = agent
	doc["run"] = map[string]any{"shape": shape}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := spec.Decode(data)
	if err != nil {
		t.Fatalf("the spec of the test: %v", err)
	}
	if _, err := spec.NewValidator().Validate(decoded); err != nil {
		t.Fatalf("the spec of the test: %v", err)
	}
	hash, err := decoded.Hash()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO control.agents (tenant, name, created_at, created_by) VALUES ($1, $2, now(), 'test')`,
			[]any{tenant, agent}},
		{`INSERT INTO control.versions (tenant, agent, hash, spec, created_at, created_by) VALUES ($1, $2, $3, $4, now(), 'test')`,
			[]any{tenant, agent, hash, stored}},
		{`INSERT INTO control.version_transitions (tenant, agent, hash, seq, to_state, actor, occurred_at) VALUES ($1, $2, $3, 1, 'draft', 'test', now())`,
			[]any{tenant, agent, hash}},
	} {
		if _, err := s.migrate.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("place the version: %v", err)
		}
	}
	return agent, hash
}

// placeState moves a version with the migration role, past the conditions
// the API does not build yet.
func (s *server) placeState(t *testing.T, agent, hash string, states ...string) {
	t.Helper()
	from := "draft"
	for i, to := range states {
		var reason *string
		if to == "suspended" {
			text := "placed by a test"
			reason = &text
		}
		_, err := s.migrate.Exec(context.Background(),
			`INSERT INTO control.version_transitions (tenant, agent, hash, seq, from_state, to_state, actor, reason, occurred_at)
			 VALUES ($1, $2, $3, $4, $5, $6, 'test', $7, now())`, s.tenant, agent, hash, i+2, from, to, reason)
		if err != nil {
			t.Fatalf("place the state %s: %v", to, err)
		}
		from = to
	}
}

func runsPath(agent, hash string) string {
	return "/v1/agents/" + agent + "/versions/" + hash + "/runs"
}

var runTables = []string{
	"control.runs", "control.run_transitions", "control.run_model_calls",
	"control.run_steps", "control.run_step_resources", "control.run_content", "audit.entries",
}

// count returns the rows of the tenant in each table a run writes.
func (s *server) count(tenant string) map[string]int {
	s.t.Helper()
	out := map[string]int{}
	for _, table := range runTables {
		var n int
		if err := s.app.QueryRow(context.Background(), `SELECT count(*) FROM `+table+` WHERE tenant = $1`, tenant).Scan(&n); err != nil {
			s.t.Fatalf("count %s: %v", table, err)
		}
		out[table] = n
	}
	return out
}

func (s *server) wantNothingWritten(t *testing.T, before map[string]int) {
	t.Helper()
	after := s.count(s.tenant)
	for _, table := range runTables {
		if after[table] != before[table] {
			t.Errorf("%s: %d rows before, %d after", table, before[table], after[table])
		}
	}
}

type auditEntry struct {
	Actor   string
	Action  string
	Refs    map[string]string
	Digests map[string]string
}

func (s *server) auditEntries(t *testing.T) []auditEntry {
	t.Helper()
	rows, err := s.app.Query(context.Background(),
		`SELECT actor, action, refs, digests FROM audit.entries WHERE tenant = $1 ORDER BY seq`, s.tenant)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (auditEntry, error) {
		var e auditEntry
		err := row.Scan(&e.Actor, &e.Action, &e.Refs, &e.Digests)
		return e, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func plainDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (s *server) verifyAudit(t *testing.T) {
	t.Helper()
	if _, err := audit.Verify(context.Background(), s.app); err != nil {
		t.Errorf("audit.Verify: %v", err)
	}
}

func TestAClientServiceStartsAnEvaluationRun(t *testing.T) {
	s := newServer(t, nil)
	agent, hash := s.placeVersion(t, s.tenant, "task")
	before := s.count(s.tenant)

	rec := s.do(http.MethodPost, runsPath(agent, hash), s.client,
		`{"input": "Where is order A-1001?", "end_user": {"customer": "C-77"}}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body %s", rec.Code, rec.Body.String())
	}
	started := decode[runResponse](t, rec)
	if started.Run == "" || started.State != StateAccepted || started.Reason != nil {
		t.Fatalf("answer = %+v, want a run in accepted", started)
	}

	var shape, kind, source, startedBy, inputDigest, endUserDigest string
	var parent *string
	var depth int
	err := s.app.QueryRow(context.Background(), `SELECT shape, kind, source, parent_run, delegation_depth, started_by, input_digest, end_user_digest
		FROM control.runs WHERE tenant = $1 AND id = $2 AND agent = $3 AND hash = $4`, s.tenant, started.Run, agent, hash).
		Scan(&shape, &kind, &source, &parent, &depth, &startedBy, &inputDigest, &endUserDigest)
	if err != nil {
		t.Fatalf("read the run: %v", err)
	}
	if shape != "task" || kind != "evaluation" || source != "api" || parent != nil || depth != 0 || startedBy != "billing-service" {
		t.Errorf("run = %s %s %s parent %v depth %d by %s", shape, kind, source, parent, depth, startedBy)
	}

	stored := map[string][]byte{}
	salts := map[string][]byte{}
	rows, err := s.app.Query(context.Background(), `SELECT kind, salt, content FROM control.run_content WHERE tenant = $1 AND run = $2`, s.tenant, started.Run)
	if err != nil {
		t.Fatal(err)
	}
	var contentKind string
	var salt, content []byte
	if _, err := pgx.ForEachRow(rows, []any{&contentKind, &salt, &content}, func() error {
		stored[contentKind], salts[contentKind] = content, salt
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if string(stored["input"]) != `"Where is order A-1001?"` || string(stored["end_user"]) != `{"customer": "C-77"}` || len(stored) != 2 {
		t.Errorf("content = %q", stored)
	}
	if inputDigest != contentDigest(salts["input"], stored["input"]) || endUserDigest != contentDigest(salts["end_user"], stored["end_user"]) {
		t.Errorf("the digests of the run are not the salted digests of its content")
	}
	if inputDigest == plainDigest(`"Where is order A-1001?"`) || endUserDigest == plainDigest(`{"customer": "C-77"}`) {
		t.Errorf("a digest of the run is the plain digest of its content")
	}

	after := s.count(s.tenant)
	for table, added := range map[string]int{"control.runs": 1, "control.run_transitions": 1, "control.run_content": 2, "audit.entries": 1,
		"control.run_steps": 0, "control.run_model_calls": 0, "control.run_step_resources": 0} {
		if after[table]-before[table] != added {
			t.Errorf("%s: %d rows added, want %d", table, after[table]-before[table], added)
		}
	}
	entries := s.auditEntries(t)
	last := entries[len(entries)-1]
	if last.Action != "run.started" || last.Actor != "billing-service" ||
		!sameMap(last.Refs, map[string]string{"agent": agent, "version": hash, "run": started.Run}) ||
		!sameMap(last.Digests, map[string]string{"spec": hash, "input": inputDigest, "end_user": endUserDigest}) {
		t.Errorf("audit entry = %+v", last)
	}
	for _, e := range entries {
		written, _ := json.Marshal(e)
		if bytes.Contains(written, []byte("A-1001")) || bytes.Contains(written, []byte("C-77")) {
			t.Errorf("an audit entry holds content of the run: %s", written)
		}
	}
	if len(s.starter.started) != 1 || s.starter.started[0] != [2]string{s.tenant, started.Run} {
		t.Errorf("started = %v, want the run once", s.starter.started)
	}

	rec = s.do(http.MethodGet, "/v1/runs/"+started.Run, token(s.tenant, "reader-1"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d; body %s", rec.Code, rec.Body.String())
	}
	shown := decode[detailResponse](t, rec)
	if shown.Run != started.Run || shown.Agent != agent || shown.Version != hash || shown.State != StateAccepted ||
		shown.Result != nil || len(shown.Steps) != 0 || shown.Usage.ModelCalls != 0 || shown.Cost.Micros != 0 ||
		!shown.CreatedAt.Equal(started.CreatedAt) {
		t.Errorf("GET = %+v", shown)
	}
	if !strings.Contains(rec.Body.String(), `"steps":[]`) {
		t.Errorf("a run without steps is not answered with an empty list: %s", rec.Body.String())
	}

	second := decode[runResponse](t, s.do(http.MethodPost, runsPath(agent, hash), s.client, body{"input": body{"order": "A-1002"}}))
	listed := decode[map[string][]runResponse](t, s.do(http.MethodGet, runsPath(agent, hash), token(s.tenant, "reader-1"), nil))["runs"]
	if len(listed) != 2 || listed[0].Run != started.Run || listed[1].Run != second.Run {
		t.Errorf("list = %+v, want the two runs in the order they started", listed)
	}
	s.verifyAudit(t)
}

func TestAnActiveVersionStartsARun(t *testing.T) {
	s := newServer(t, nil)
	agent, hash := s.placeVersion(t, s.tenant, "task")
	s.placeState(t, agent, hash, "active")
	if rec := s.do(http.MethodPost, runsPath(agent, hash), s.client, body{"input": "Where is order A-1001?"}); rec.Code != http.StatusAccepted {
		t.Errorf("status = %d, want 202; body %s", rec.Code, rec.Body.String())
	}
}

func TestAnotherRoleStartsNoRun(t *testing.T) {
	s := newServer(t, nil)
	agent, hash := s.placeVersion(t, s.tenant, "task")
	before := s.count(s.tenant)
	for _, roles := range [][]string{{"spec_author"}, {"owner"}, {"approver"}, {"spec_author", "owner", "approver"}, {}} {
		t.Run(strings.Join(roles, "+"), func(t *testing.T) {
			rec := s.do(http.MethodPost, runsPath(agent, hash), token(s.tenant, "someone", roles...), body{"input": "Where is order A-1001?"})
			wantError(t, rec, http.StatusForbidden, apierror.CodeForbidden)
		})
	}
	if rec := s.do(http.MethodPost, runsPath(agent, hash), "", body{"input": "x"}); rec.Code != http.StatusUnauthorized {
		t.Errorf("without a token: status = %d, want 401", rec.Code)
	}
	s.wantNothingWritten(t, before)
	if len(s.starter.started) != 0 {
		t.Errorf("a workflow was started: %v", s.starter.started)
	}
}

func TestARunOrAVersionOfAnotherTenantAnswers404(t *testing.T) {
	s := newServer(t, nil)
	agent, hash := s.placeVersion(t, s.tenant, "task")
	started := decode[runResponse](t, s.do(http.MethodPost, runsPath(agent, hash), s.client, body{"input": "Where is order A-1001?"}))

	other := unique("tenant")
	otherClient := token(other, "billing-service", "client_service")
	before, beforeOther := s.count(s.tenant), s.count(other)

	wantError(t, s.do(http.MethodPost, runsPath(agent, hash), otherClient, body{"input": "x"}), http.StatusNotFound, apierror.CodeNotFound)
	wantError(t, s.do(http.MethodGet, runsPath(agent, hash), otherClient, nil), http.StatusNotFound, apierror.CodeNotFound)
	wantError(t, s.do(http.MethodGet, "/v1/runs/"+started.Run, otherClient, nil), http.StatusNotFound, apierror.CodeNotFound)

	wantError(t, s.do(http.MethodPost, runsPath(agent, "sha256:"+strings.Repeat("0", 64)), s.client, body{"input": "x"}), http.StatusNotFound, apierror.CodeNotFound)
	wantError(t, s.do(http.MethodPost, runsPath(unique("agent"), hash), s.client, body{"input": "x"}), http.StatusNotFound, apierror.CodeNotFound)
	wantError(t, s.do(http.MethodGet, "/v1/runs/"+unique("run"), s.client, nil), http.StatusNotFound, apierror.CodeNotFound)

	s.wantNothingWritten(t, before)
	for table, n := range s.count(other) {
		if n != beforeOther[table] {
			t.Errorf("%s gained a row of the other tenant", table)
		}
	}
	if len(s.starter.started) != 1 {
		t.Errorf("started = %v, want only the run of the tenant", s.starter.started)
	}
}

func TestAVersionThatIsNotInDraftOrActiveStartsNoRun(t *testing.T) {
	for state, path := range map[string][]string{
		"suspended":  {"active", "suspended"},
		"deprecated": {"active", "deprecated"},
		"retired":    {"retired"},
	} {
		t.Run(state, func(t *testing.T) {
			s := newServer(t, nil)
			agent, hash := s.placeVersion(t, s.tenant, "task")
			s.placeState(t, agent, hash, path...)
			before := s.count(s.tenant)
			e := wantError(t, s.do(http.MethodPost, runsPath(agent, hash), s.client, body{"input": "Where is order A-1001?"}),
				http.StatusConflict, apierror.CodeVersionNotRunnable)
			if !strings.Contains(e.Error.Message, state) {
				t.Errorf("message = %q, want it to name %s", e.Error.Message, state)
			}
			s.wantNothingWritten(t, before)
			if len(s.starter.started) != 0 {
				t.Errorf("a workflow was started")
			}
		})
	}
}

func TestAVersionWhoseSpecStatesASessionStartsNoRun(t *testing.T) {
	s := newServer(t, nil)
	agent, hash := s.placeVersion(t, s.tenant, "session")
	before := s.count(s.tenant)
	wantError(t, s.do(http.MethodPost, runsPath(agent, hash), s.client, body{"input": "Hello"}),
		http.StatusUnprocessableEntity, apierror.CodeUnsupportedShape)
	s.wantNothingWritten(t, before)
	if len(s.starter.started) != 0 {
		t.Errorf("a workflow was started")
	}
}

func TestAStartIsRefusedForItsBody(t *testing.T) {
	s := newServer(t, nil)
	agent, hash := s.placeVersion(t, s.tenant, "task")
	before := s.count(s.tenant)
	cases := map[string]struct {
		payload string
		status  int
	}{
		"no input":                {`{"end_user": {"customer": "C-77"}}`, http.StatusBadRequest},
		"a null input":            {`{"input": null}`, http.StatusBadRequest},
		"claims that are a list":  {`{"input": "x", "end_user": ["C-77"]}`, http.StatusBadRequest},
		"claims that are null":    {`{"input": "x", "end_user": null}`, http.StatusBadRequest},
		"claims that are a text":  {`{"input": "x", "end_user": "C-77"}`, http.StatusBadRequest},
		"an unknown field":        {`{"input": "x", "webhook_url": "https://client.example.com/hook"}`, http.StatusBadRequest},
		"two values":              {`{"input": "x"} {"input": "y"}`, http.StatusBadRequest},
		"not JSON":                {`input=x`, http.StatusBadRequest},
		"a body beyond the limit": {`{"input": "` + strings.Repeat("x", MaxBodyBytes) + `"}`, http.StatusRequestEntityTooLarge},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			wantError(t, s.do(http.MethodPost, runsPath(agent, hash), s.client, tc.payload), tc.status, apierror.CodeInvalidBody)
		})
	}
	s.wantNothingWritten(t, before)
	if len(s.starter.started) != 0 {
		t.Errorf("a workflow was started")
	}
}

func TestAFailedAuditAppendLeavesNoRowOfTheRun(t *testing.T) {
	working := newServer(t, nil)
	failing := newServer(t, failingAppender{})
	failing.tenant, failing.client = working.tenant, working.client
	agent, hash := working.placeVersion(t, working.tenant, "task")
	before := working.count(working.tenant)

	rec := failing.do(http.MethodPost, runsPath(agent, hash), failing.client, body{"input": "Where is order A-1001?"})
	wantError(t, rec, http.StatusInternalServerError, apierror.CodeInternal)
	if strings.Contains(rec.Body.String(), "unavailable") {
		t.Errorf("the answer holds the internal error: %s", rec.Body.String())
	}
	working.wantNothingWritten(t, before)
	if len(failing.starter.started) != 0 {
		t.Errorf("a workflow was started for a run that was not recorded")
	}
}

func TestARunWhoseWorkflowCannotBeStartedIsRecordedAsFailed(t *testing.T) {
	s := newServer(t, nil)
	s.starter.err = errors.New("dial tcp 127.0.0.1:1: connection refused")
	agent, hash := s.placeVersion(t, s.tenant, "task")

	rec := s.do(http.MethodPost, runsPath(agent, hash), s.client, body{"input": "Where is order A-1001?"})
	e := wantError(t, rec, http.StatusServiceUnavailable, apierror.CodeRunNotStarted)
	if strings.Contains(rec.Body.String(), "connection refused") {
		t.Errorf("the answer holds the error of the engine: %s", rec.Body.String())
	}
	run := s.starter.started[0][1]
	if !strings.Contains(e.Error.Message, run) {
		t.Errorf("message = %q, want it to name the run %s", e.Error.Message, run)
	}

	shown := decode[detailResponse](t, s.do(http.MethodGet, "/v1/runs/"+run, s.client, nil))
	if shown.State != StateFailed || shown.Reason == nil || *shown.Reason != ReasonNotStarted {
		t.Errorf("run = %s, reason %v; want failed with not_started", shown.State, shown.Reason)
	}
	entries := s.auditEntries(t)
	last := entries[len(entries)-1]
	if last.Action != "run.failed" || last.Actor != "control-plane" ||
		!sameMap(last.Refs, map[string]string{"agent": agent, "version": hash, "run": run, "reason": "not_started"}) {
		t.Errorf("audit entry = %+v", last)
	}
	if entries[len(entries)-2].Action != "run.started" {
		t.Errorf("the start of the run is not recorded before its failure: %+v", entries)
	}
	s.verifyAudit(t)
}

// A start can reach the engine and still answer with an error. The workflow
// then owns the run, and the API must not record it as failed.
func TestAStartThatAnsweredWithAnErrorAfterTheWorkflowBeganLeavesTheRunToIt(t *testing.T) {
	s := newServer(t, nil)
	s.starter.err = context.DeadlineExceeded
	s.starter.before = func(tenant, run string) {
		_, err := s.migrate.Exec(context.Background(), `INSERT INTO control.run_transitions (tenant, run, seq, from_state, to_state, actor, occurred_at)
			VALUES ($1, $2, 2, 'accepted', 'running', 'control-plane', now())`, tenant, run)
		if err != nil {
			t.Errorf("place the transition: %v", err)
		}
	}
	agent, hash := s.placeVersion(t, s.tenant, "task")
	before := s.count(s.tenant)

	rec := s.do(http.MethodPost, runsPath(agent, hash), s.client, body{"input": "Where is order A-1001?"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body %s", rec.Code, rec.Body.String())
	}
	run := decode[runResponse](t, rec).Run
	shown := decode[detailResponse](t, s.do(http.MethodGet, "/v1/runs/"+run, s.client, nil))
	if shown.State != StateRunning {
		t.Errorf("state = %s, want running", shown.State)
	}
	after := s.count(s.tenant)
	if after["audit.entries"]-before["audit.entries"] != 1 || after["control.run_transitions"]-before["control.run_transitions"] != 2 {
		t.Errorf("rows: before %v, after %v; want the start and the two transitions", before, after)
	}
}

func TestTheApplicationRoleCannotChangeTheRecordOfARun(t *testing.T) {
	s := newServer(t, nil)
	agent, hash := s.placeVersion(t, s.tenant, "task")
	s.do(http.MethodPost, runsPath(agent, hash), s.client, body{"input": "Where is order A-1001?"})
	for _, table := range runTables[:6] {
		for _, statement := range []string{
			`UPDATE ` + table + ` SET tenant = tenant WHERE tenant = $1`,
			`DELETE FROM ` + table + ` WHERE tenant = $1`,
		} {
			_, err := s.app.Exec(context.Background(), statement, s.tenant)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
				t.Errorf("%s: err = %v, want SQLSTATE 42501", statement, err)
			}
		}
		_, err := s.app.Exec(context.Background(), `TRUNCATE `+table+` CASCADE`)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("TRUNCATE %s: err = %v, want SQLSTATE 42501", table, err)
		}
	}
}
