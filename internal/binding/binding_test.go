package binding

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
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

type server struct {
	t       *testing.T
	handler http.Handler
	app     *pgxpool.Pool
	migrate *pgxpool.Pool
	tenant  string
	author  string
	owner   string
}

type failingAppender struct{}

func (failingAppender) Append(context.Context, pgx.Tx, audit.Entry) (audit.Record, error) {
	return audit.Record{}, errors.New("the audit store is unavailable")
}

func newServer(t *testing.T, appender audit.Appender) *server {
	t.Helper()
	return newServerOn(t, pool(t, config.EnvDatabaseURL), appender)
}

func newServerOn(t *testing.T, app *pgxpool.Pool, appender audit.Appender) *server {
	t.Helper()
	migrate := pool(t, config.EnvMigrateDatabaseURL)
	if appender == nil {
		appender = audit.NewStore(time.Now)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	// A clock finer than the microseconds Postgres keeps, wherever the tests
	// run: a revision is answered as it is stored.
	now := func() time.Time { return time.Now().Truncate(time.Microsecond).Add(123 * time.Nanosecond) }
	New(app, appender, now, logger).Routes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		apierror.Write(w, http.StatusNotFound, apierror.CodeNotFound, "no such path")
	})
	tenant := unique("tenant")
	return &server{
		t:       t,
		handler: auth.Authenticate(tokenVerifier{}, logger)(mux),
		app:     app,
		migrate: migrate,
		tenant:  tenant,
		author:  token(tenant, "author-1", "spec_author"),
		owner:   token(tenant, "owner-1", "owner"),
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
	switch b := payload.(type) {
	case nil:
	case string:
		reader = strings.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			s.t.Fatalf("marshal body: %v", err)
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
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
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
		t.Errorf("code = %q, want %q (%s)", e.Error.Code, code, e.Error.Message)
	}
	return e
}

func wantBinding(t *testing.T, rec *httptest.ResponseRecorder) response {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	return decode[response](t, rec)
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

const toolTemplate = `{
  "type": "http",
  "description": "A tool of the test.",
  "input_schema": {"type": "object"},
  "output_schema": true,
  "effect": {"kind": "read"},
  "private_data": false,
  "untrusted_output": false
}`

// placeVersion stores a version in draft with the migration role, as
// creation would: the agent when it is new, the spec as the Go types write
// it, and transition 1. It returns the hash.
func (s *server) placeVersion(t *testing.T, agent string, tools, domains []string) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(specTemplate), &doc); err != nil {
		t.Fatal(err)
	}
	doc["name"] = agent
	declared := map[string]any{}
	for _, name := range tools {
		declared[name] = json.RawMessage(toolTemplate)
	}
	doc["tools"] = declared
	doc["allowlists"] = map[string]any{"domains": domains}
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
		{`INSERT INTO control.agents (tenant, name, created_at, created_by) VALUES ($1, $2, now(), 'test') ON CONFLICT DO NOTHING`,
			[]any{s.tenant, agent}},
		{`INSERT INTO control.versions (tenant, agent, hash, spec, created_at, created_by) VALUES ($1, $2, $3, $4, now(), 'test')`,
			[]any{s.tenant, agent, hash, stored}},
		{`INSERT INTO control.version_transitions (tenant, agent, hash, seq, to_state, actor, occurred_at) VALUES ($1, $2, $3, 1, 'draft', 'test', now())`,
			[]any{s.tenant, agent, hash}},
	} {
		if _, err := s.migrate.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("place the version: %v", err)
		}
	}
	return hash
}

func (s *server) retire(t *testing.T, agent, hash string) {
	t.Helper()
	_, err := s.migrate.Exec(context.Background(),
		`INSERT INTO control.version_transitions (tenant, agent, hash, seq, from_state, to_state, actor, occurred_at)
		 VALUES ($1, $2, $3, 2, 'draft', 'retired', 'test', now())`, s.tenant, agent, hash)
	if err != nil {
		t.Fatalf("retire the version: %v", err)
	}
}

// agent places one version that declares lookup_order and send_email and
// lists two hosts, and returns the name of its agent.
func (s *server) agent(t *testing.T) string {
	t.Helper()
	agent := unique("agent")
	s.placeVersion(t, agent, []string{"lookup_order", "send_email"}, []string{"orders.example.com", "mail.example.com"})
	return agent
}

func bindingPath(agent, set, tool string) string {
	return "/v1/agents/" + agent + "/bindings/" + set + "/" + tool
}

func listPath(agent string) string { return "/v1/agents/" + agent + "/bindings" }

const (
	ordersURL = "https://orders.example.com/tools/lookup_order"
	ordersRef = "ORDERS_TEST_KEY"
)

func ordersBinding() body { return body{"url": ordersURL, "secret_ref": ordersRef} }

type counts struct{ bindings, audit int }

func (s *server) count() counts {
	s.t.Helper()
	var c counts
	for table, dst := range map[string]*int{"control.bindings": &c.bindings, "audit.entries": &c.audit} {
		if err := s.app.QueryRow(context.Background(), `SELECT count(*) FROM `+table+` WHERE tenant = $1`, s.tenant).Scan(dst); err != nil {
			s.t.Fatalf("count %s: %v", table, err)
		}
	}
	return c
}

func (s *server) wantNothingWritten(t *testing.T, before counts) {
	t.Helper()
	if after := s.count(); after != before {
		t.Errorf("rows changed: before %+v, after %+v", before, after)
	}
}

func (s *server) wantWritten(t *testing.T, before counts, revisions int) {
	t.Helper()
	want := counts{bindings: before.bindings + revisions, audit: before.audit + revisions}
	if after := s.count(); after != want {
		t.Errorf("rows: before %+v, after %+v, want %+v", before, after, want)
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

func (s *server) list(t *testing.T, agent string) []response {
	t.Helper()
	rec := s.do(http.MethodGet, listPath(agent), token(s.tenant, "service-1", "client_service"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status = %d, body %s", rec.Code, rec.Body.String())
	}
	return decode[struct {
		Bindings []response `json:"bindings"`
	}](t, rec).Bindings
}

func TestASpecAuthorSetsATestBindingAndAnOwnerAProductionOne(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)
	before := s.count()

	test := wantBinding(t, s.do(http.MethodPut, bindingPath(agent, "test", "lookup_order"), s.author, ordersBinding()))
	if test.Agent != agent || test.Set != "test" || test.Tool != "lookup_order" || test.Revision != 1 || test.Removed ||
		test.URL == nil || *test.URL != ordersURL || test.SecretRef == nil || *test.SecretRef != ordersRef || test.CreatedBy != "author-1" {
		t.Errorf("test binding = %+v", test)
	}
	production := wantBinding(t, s.do(http.MethodPut, bindingPath(agent, "production", "send_email"), s.owner,
		body{"url": "https://mail.example.com/send", "secret_ref": "MAIL_KEY"}))
	if production.Set != "production" || production.Revision != 1 || production.CreatedBy != "owner-1" {
		t.Errorf("production binding = %+v", production)
	}
	s.wantWritten(t, before, 2)

	entries := s.auditEntries(t)
	if len(entries) != 2 {
		t.Fatalf("audit entries = %+v, want two", entries)
	}
	first := entries[0]
	if first.Actor != "author-1" || first.Action != "binding.set" ||
		!sameMap(first.Refs, map[string]string{"agent": agent, "set": "test", "tool": "lookup_order", "revision": "1"}) ||
		!sameMap(first.Digests, map[string]string{"binding": digest(ordersURL, ordersRef)}) {
		t.Errorf("entry of the test binding = %+v", first)
	}
	if second := entries[1]; second.Actor != "owner-1" || second.Action != "binding.set" || second.Refs["set"] != "production" {
		t.Errorf("entry of the production binding = %+v", second)
	}
	for _, e := range entries {
		for _, held := range []map[string]string{e.Refs, e.Digests} {
			for _, v := range held {
				if strings.Contains(v, "example.com") || strings.Contains(v, "_KEY") {
					t.Errorf("an audit entry holds the address or the reference: %+v", e)
				}
			}
		}
	}

	listed := s.list(t, agent)
	if len(listed) != 2 || listed[0].Set != "production" || listed[0].Tool != "send_email" || listed[1].Set != "test" ||
		*listed[1].URL != ordersURL || *listed[1].SecretRef != ordersRef || listed[1].Revision != 1 {
		t.Errorf("list = %+v", listed)
	}
	if _, err := audit.Verify(context.Background(), s.app); err != nil {
		t.Errorf("audit.Verify: %v", err)
	}
}

func TestAChangedBindingIsANewRevisionThatNamesTheOneItReplaces(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)
	path := bindingPath(agent, "test", "lookup_order")
	wantBinding(t, s.do(http.MethodPut, path, s.author, ordersBinding()))
	before := s.count()

	changed := wantBinding(t, s.do(http.MethodPut, path, s.author, body{"url": ordersURL, "secret_ref": "ORDERS_ROTATED_KEY"}))
	if changed.Revision != 2 || *changed.SecretRef != "ORDERS_ROTATED_KEY" {
		t.Errorf("changed binding = %+v", changed)
	}
	s.wantWritten(t, before, 1)
	entries := s.auditEntries(t)
	last := entries[len(entries)-1]
	if last.Action != "binding.set" || last.Refs["revision"] != "2" || !sameMap(last.Digests, map[string]string{
		"binding": digest(ordersURL, "ORDERS_ROTATED_KEY"), "binding_previous": digest(ordersURL, ordersRef),
	}) {
		t.Errorf("entry = %+v", last)
	}
	if listed := s.list(t, agent); len(listed) != 1 || listed[0].Revision != 2 {
		t.Errorf("list = %+v, want the second revision alone", listed)
	}
}

func TestAPutEqualToTheCurrentRevisionWritesNothing(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)
	path := bindingPath(agent, "test", "lookup_order")
	first := wantBinding(t, s.do(http.MethodPut, path, s.author, ordersBinding()))
	before := s.count()

	again := wantBinding(t, s.do(http.MethodPut, path, token(s.tenant, "author-2", "spec_author"), ordersBinding()))
	if again.Revision != 1 || again.CreatedBy != "author-1" || !again.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("repeated PUT = %+v, want the stored revision %+v", again, first)
	}
	s.wantNothingWritten(t, before)
}

func TestDeleteStoresARevisionThatRemovesTheBinding(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)
	path := bindingPath(agent, "test", "lookup_order")
	wantBinding(t, s.do(http.MethodPut, path, s.author, ordersBinding()))
	before := s.count()

	removed := wantBinding(t, s.do(http.MethodDelete, path, s.author, nil))
	if removed.Revision != 2 || !removed.Removed || removed.URL != nil || removed.SecretRef != nil {
		t.Errorf("removal = %+v", removed)
	}
	s.wantWritten(t, before, 1)
	entries := s.auditEntries(t)
	last := entries[len(entries)-1]
	if last.Action != "binding.removed" || last.Refs["revision"] != "2" ||
		!sameMap(last.Digests, map[string]string{"binding_previous": digest(ordersURL, ordersRef)}) {
		t.Errorf("entry = %+v", last)
	}
	if listed := s.list(t, agent); len(listed) != 0 {
		t.Errorf("list = %+v, want none", listed)
	}

	before = s.count()
	wantError(t, s.do(http.MethodDelete, path, s.author, nil), http.StatusNotFound, "not_found")
	s.wantNothingWritten(t, before)

	// The same address again is a change, since the current revision is the removal.
	back := wantBinding(t, s.do(http.MethodPut, path, s.author, ordersBinding()))
	if back.Revision != 3 || back.Removed {
		t.Errorf("binding set after its removal = %+v", back)
	}
	entries = s.auditEntries(t)
	if last := entries[len(entries)-1]; !sameMap(last.Digests, map[string]string{"binding": digest(ordersURL, ordersRef)}) {
		t.Errorf("entry after a removal = %+v, want no previous digest", last)
	}
}

func TestABindingIsRefusedWithNothingWritten(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)

	// A host and a tool that only a retired version of the agent holds.
	retired := s.placeVersion(t, agent, []string{"lookup_order", "legacy_lookup"}, []string{"legacy.example.com"})
	s.retire(t, agent, retired)
	// A host listed by a version that does not declare the tool.
	s.placeVersion(t, agent, []string{"fetch_page"}, []string{"help.example.com"})

	both := token(s.tenant, "admin-1", "spec_author", "owner")
	cases := []struct {
		name    string
		set     string
		tool    string
		tok     string
		payload any
		status  int
		code    string
		message string
	}{
		{"a URL that is not https", "test", "lookup_order", s.author,
			body{"url": "http://orders.example.com/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "https"},
		{"a URL without a scheme", "test", "lookup_order", s.author,
			body{"url": "orders.example.com/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "https"},
		{"a URL with user information", "test", "lookup_order", s.author,
			body{"url": "https://agent:synthetic@orders.example.com/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "user information"},
		{"a URL with a user name alone", "test", "lookup_order", s.author,
			body{"url": "https://orders.example.com@mail.example.com/", "secret_ref": ordersRef}, 422, "invalid_binding", "user information"},
		{"a URL with a query", "test", "lookup_order", s.author,
			body{"url": ordersURL + "?api_key=synthetic-value-of-a-key", "secret_ref": ordersRef}, 422, "invalid_binding", "query"},
		{"a URL with an empty query", "test", "lookup_order", s.author,
			body{"url": ordersURL + "?", "secret_ref": ordersRef}, 422, "invalid_binding", "query"},
		{"a URL with a fragment", "test", "lookup_order", s.author,
			body{"url": ordersURL + "#synthetic-value-of-a-key", "secret_ref": ordersRef}, 422, "invalid_binding", "fragment"},
		{"a URL with an empty fragment", "test", "lookup_order", s.author,
			body{"url": ordersURL + "#", "secret_ref": ordersRef}, 422, "invalid_binding", "fragment"},
		{"a host that is an IPv4 address", "test", "lookup_order", s.author,
			body{"url": "https://203.0.113.7/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "address"},
		{"a host that is an IPv6 address", "test", "lookup_order", s.author,
			body{"url": "https://[2001:db8::7]/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "address"},
		{"a URL without a host", "test", "lookup_order", s.author,
			body{"url": "https:///tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "host"},
		{"a host no version lists", "test", "lookup_order", s.author,
			body{"url": "https://orders.example.net/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "lists the host"},
		{"a subdomain of a listed host", "test", "lookup_order", s.author,
			body{"url": "https://eu.orders.example.com/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "lists the host"},
		{"a listed host written in another case", "test", "lookup_order", s.author,
			body{"url": "https://Orders.Example.com/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "lists the host"},
		{"a host only a retired version lists", "test", "lookup_order", s.author,
			body{"url": "https://legacy.example.com/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "lists the host"},
		{"a host listed by a version that does not declare the tool", "test", "lookup_order", s.author,
			body{"url": "https://help.example.com/tools/lookup_order", "secret_ref": ordersRef}, 422, "invalid_binding", "lists the host"},
		{"a tool no version declares", "test", "refund_order", s.author, ordersBinding(), 422, "invalid_binding", "declares the tool"},
		{"a tool only a retired version declares", "test", "legacy_lookup", s.author,
			body{"url": "https://legacy.example.com/tools/legacy_lookup", "secret_ref": ordersRef}, 422, "invalid_binding", "declares the tool"},
		{"a secret_ref in lowercase", "test", "lookup_order", s.author,
			body{"url": ordersURL, "secret_ref": "orders_test_key"}, 422, "invalid_binding", "secret_ref"},
		{"a secret_ref that starts with a digit", "test", "lookup_order", s.author,
			body{"url": ordersURL, "secret_ref": "1_ORDERS"}, 422, "invalid_binding", "secret_ref"},
		{"a secret_ref of 64 characters", "test", "lookup_order", s.author,
			body{"url": ordersURL, "secret_ref": strings.Repeat("K", 64)}, 422, "invalid_binding", "secret_ref"},
		{"an empty secret_ref", "test", "lookup_order", s.author,
			body{"url": ordersURL, "secret_ref": ""}, 422, "invalid_binding", "secret_ref"},
		{"a secret in the place of its reference", "test", "lookup_order", s.author,
			body{"url": ordersURL, "secret_ref": "synthetic-value-of-a-key"}, 422, "invalid_binding", "secret_ref"},

		{"a production binding set by a spec_author", "production", "lookup_order", s.author, ordersBinding(), 403, "forbidden", ""},
		{"a test binding set by an owner", "test", "lookup_order", s.owner, ordersBinding(), 403, "forbidden", ""},
		{"a test binding set by a client_service", "test", "lookup_order",
			token(s.tenant, "service-1", "client_service"), ordersBinding(), 403, "forbidden", ""},
		{"a test binding set by an approver", "test", "lookup_order",
			token(s.tenant, "approver-1", "approver"), ordersBinding(), 403, "forbidden", ""},
		{"a production binding set by a subject without a role", "production", "lookup_order",
			token(s.tenant, "nobody-1"), ordersBinding(), 403, "forbidden", ""},
		{"no token", "test", "lookup_order", "", ordersBinding(), 401, "unauthenticated", ""},

		{"a set that does not exist", "staging", "lookup_order", both, ordersBinding(), 404, "not_found", ""},
		{"a body without a secret_ref", "test", "lookup_order", s.author, body{"url": ordersURL}, 400, "invalid_body", ""},
		{"a body without a url", "test", "lookup_order", s.author, body{"secret_ref": ordersRef}, 400, "invalid_body", ""},
		{"a body with an unknown field", "test", "lookup_order", s.author,
			body{"url": ordersURL, "secret_ref": ordersRef, "secret": "synthetic-value-of-a-key"}, 400, "invalid_body", ""},
		{"a body that is not JSON", "test", "lookup_order", s.author, "url=" + ordersURL, 400, "invalid_body", ""},
		{"a body larger than the limit", "test", "lookup_order", s.author,
			body{"url": ordersURL + "?" + strings.Repeat("a", MaxBodyBytes), "secret_ref": ordersRef}, 413, "invalid_body", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := s.count()
			e := wantError(t, s.do(http.MethodPut, bindingPath(agent, tc.set, tc.tool), tc.tok, tc.payload), tc.status, tc.code)
			if !strings.Contains(e.Error.Message, tc.message) {
				t.Errorf("message %q does not hold %q", e.Error.Message, tc.message)
			}
			s.wantNothingWritten(t, before)
		})
	}
	if listed := s.list(t, agent); len(listed) != 0 {
		t.Errorf("list = %+v, want none", listed)
	}
}

func TestARemovalIsRefusedWithNothingWritten(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)
	wantBinding(t, s.do(http.MethodPut, bindingPath(agent, "test", "lookup_order"), s.author, ordersBinding()))
	wantBinding(t, s.do(http.MethodPut, bindingPath(agent, "production", "lookup_order"), s.owner, ordersBinding()))
	before := s.count()

	wantError(t, s.do(http.MethodDelete, bindingPath(agent, "production", "lookup_order"), s.author, nil), http.StatusForbidden, "forbidden")
	wantError(t, s.do(http.MethodDelete, bindingPath(agent, "test", "lookup_order"), s.owner, nil), http.StatusForbidden, "forbidden")
	wantError(t, s.do(http.MethodDelete, bindingPath(agent, "test", "send_email"), s.author, nil), http.StatusNotFound, "not_found")
	wantError(t, s.do(http.MethodDelete, bindingPath(agent, "staging", "lookup_order"), s.author, nil), http.StatusNotFound, "not_found")
	s.wantNothingWritten(t, before)
	if listed := s.list(t, agent); len(listed) != 2 {
		t.Errorf("list = %+v, want both bindings", listed)
	}
}

func TestABindingOfAnAgentOfAnotherTenantAnswers404(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)
	path := bindingPath(agent, "test", "lookup_order")
	wantBinding(t, s.do(http.MethodPut, path, s.author, ordersBinding()))
	before := s.count()

	otherTenant := unique("tenant")
	other := token(otherTenant, "author-9", "spec_author", "owner")
	countOther := func() (n int) {
		if err := s.app.QueryRow(context.Background(),
			`SELECT (SELECT count(*) FROM control.bindings WHERE tenant = $1) + (SELECT count(*) FROM audit.entries WHERE tenant = $1)`,
			otherTenant).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	wantError(t, s.do(http.MethodPut, path, other, body{"url": ordersURL, "secret_ref": "ANOTHER_KEY"}), http.StatusNotFound, "not_found")
	wantError(t, s.do(http.MethodPut, bindingPath(agent, "production", "lookup_order"), other, ordersBinding()), http.StatusNotFound, "not_found")
	wantError(t, s.do(http.MethodDelete, path, other, nil), http.StatusNotFound, "not_found")
	wantError(t, s.do(http.MethodGet, listPath(agent), other, nil), http.StatusNotFound, "not_found")
	wantError(t, s.do(http.MethodGet, listPath(unique("agent")), s.author, nil), http.StatusNotFound, "not_found")

	s.wantNothingWritten(t, before)
	if n := countOther(); n != 0 {
		t.Errorf("the other tenant holds %d rows, want none", n)
	}
	if listed := s.list(t, agent); len(listed) != 1 || *listed[0].SecretRef != ordersRef {
		t.Errorf("list = %+v, want the binding unchanged", listed)
	}
}

func TestAFailedAuditAppendRollsTheRevisionBack(t *testing.T) {
	working := newServer(t, nil)
	agent := working.agent(t)
	path := bindingPath(agent, "test", "lookup_order")

	failing := newServer(t, failingAppender{})
	failing.tenant, failing.author = working.tenant, working.author
	before := working.count()

	rec := failing.do(http.MethodPut, path, failing.author, ordersBinding())
	wantError(t, rec, http.StatusInternalServerError, "internal")
	if strings.Contains(rec.Body.String(), "unavailable") {
		t.Errorf("the body shows the internal error: %s", rec.Body.String())
	}
	working.wantNothingWritten(t, before)

	wantBinding(t, working.do(http.MethodPut, path, working.author, ordersBinding()))
	before = working.count()
	wantError(t, failing.do(http.MethodDelete, path, failing.author, nil), http.StatusInternalServerError, "internal")
	working.wantNothingWritten(t, before)
	if listed := working.list(t, agent); len(listed) != 1 || listed[0].Revision != 1 {
		t.Errorf("list = %+v, want the first revision", listed)
	}
}

// heldAppender appends like the store it wraps, after reporting that a
// request reached the append and waiting to be released.
type heldAppender struct {
	audit.Appender
	reached chan struct{}
	release chan struct{}
}

func (h heldAppender) Append(ctx context.Context, tx pgx.Tx, e audit.Entry) (audit.Record, error) {
	h.reached <- struct{}{}
	<-h.release
	return h.Appender.Append(ctx, tx, e)
}

func TestTheSecondOfTwoConcurrentChangesAnswers409(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(databaseURL(t, config.EnvDatabaseURL))
	if err != nil {
		t.Fatalf("%s: %v", config.EnvDatabaseURL, err)
	}
	// Named so that the test finds its own connection in pg_stat_activity.
	application := unique("binding-race")
	cfg.ConnConfig.RuntimeParams["application_name"] = application
	app, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)

	held := heldAppender{Appender: audit.NewStore(time.Now), reached: make(chan struct{}), release: make(chan struct{})}
	s := newServerOn(t, app, held)
	agent := s.agent(t)
	path := bindingPath(agent, "test", "lookup_order")
	before := s.count()

	// The first change inserts its revision and stops before its audit entry,
	// with its transaction open.
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- s.do(http.MethodPut, path, s.author, ordersBinding()) }()
	<-held.reached

	// The second read no revision either, so it inserts the same one and
	// waits for the first transaction to end.
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		second <- s.do(http.MethodPut, path, s.author, body{"url": ordersURL, "secret_ref": "ANOTHER_KEY"})
	}()
	deadline := time.Now().Add(10 * time.Second)
	for waiting := 0; waiting == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the second change never waited for the first")
		}
		if err := s.migrate.QueryRow(context.Background(),
			`SELECT count(*) FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock'`,
			application).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(held.release)

	stored := wantBinding(t, <-first)
	wantError(t, <-second, http.StatusConflict, "conflict")
	if stored.Revision != 1 || *stored.SecretRef != ordersRef {
		t.Errorf("stored = %+v", stored)
	}
	s.wantWritten(t, before, 1)
	if listed := s.list(t, agent); len(listed) != 1 || *listed[0].SecretRef != ordersRef {
		t.Errorf("list = %+v, want the first change alone", listed)
	}
}

func TestConcurrentChangesLeaveOneRevisionAndOneEntryForEachThatWasAccepted(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)
	path := bindingPath(agent, "test", "lookup_order")
	before := s.count()

	const writers = 8
	codes := make(chan int, writers)
	start := make(chan struct{})
	for i := range writers {
		go func() {
			<-start
			codes <- s.do(http.MethodPut, path, s.author, body{"url": ordersURL, "secret_ref": "KEY_" + strconv.Itoa(i)}).Code
		}()
	}
	close(start)
	accepted := 0
	for range writers {
		switch code := <-codes; code {
		case http.StatusOK:
			accepted++
		case http.StatusConflict:
		default:
			t.Errorf("status = %d, want 200 or 409", code)
		}
	}
	if accepted == 0 {
		t.Fatalf("no change was accepted")
	}
	s.wantWritten(t, before, accepted)
	if listed := s.list(t, agent); len(listed) != 1 || int(listed[0].Revision) != accepted {
		t.Errorf("list = %+v, want revision %d", listed, accepted)
	}
	if _, err := audit.Verify(context.Background(), s.app); err != nil {
		t.Errorf("audit.Verify: %v", err)
	}
}

func TestTheApplicationRoleCannotChangeARevision(t *testing.T) {
	s := newServer(t, nil)
	agent := s.agent(t)
	wantBinding(t, s.do(http.MethodPut, bindingPath(agent, "test", "lookup_order"), s.author, ordersBinding()))

	for name, sql := range map[string]string{
		"update":   `UPDATE control.bindings SET url = 'https://orders.example.net/' WHERE tenant = $1`,
		"delete":   `DELETE FROM control.bindings WHERE tenant = $1`,
		"truncate": `TRUNCATE control.bindings`,
	} {
		t.Run(name, func(t *testing.T) {
			var args []any
			if strings.Contains(sql, "$1") {
				args = append(args, s.tenant)
			}
			_, err := s.app.Exec(context.Background(), sql, args...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
				t.Errorf("%s as the application role returned %v, want SQLSTATE 42501", name, err)
			}
		})
	}
}
