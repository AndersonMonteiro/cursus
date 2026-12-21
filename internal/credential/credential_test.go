package credential

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/config"
	"github.com/AndersonMonteiro/cursus/internal/spec"
	"github.com/AndersonMonteiro/cursus/internal/tool"
)

// Nothing in the control schema or the audit log can be deleted, so every
// test works in a tenant of its own and asserts on that tenant.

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

func unique(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

const specTemplate = `{
  "format": "cursus.agent/v1",
  "name": "order-helper",
  "task": {"description": "Answers questions about orders.", "success_criterion": "The answer states the status of the order."},
  "instructions": "Look the order up before answering.",
  "run": {"shape": "task"},
  "model": {"provider": "example", "id": "example-model-2026-01-01", "parameters": {}},
  "risk_tier": "low",
  "untrusted_inputs": [],
  "budgets": {"max_steps": 6, "max_cost": {"amount": 200, "currency": "USD"}},
  "tools": {
    "lookup_order": {
      "type": "http",
      "description": "Reads one order by its identifier.",
      "input_schema": {
        "type": "object",
        "properties": {"order_id": {"type": "string", "maxLength": 32}},
        "required": ["order_id"],
        "additionalProperties": false
      },
      "output_schema": {"type": "object", "properties": {"status": {"type": "string"}}, "required": ["status"]},
      "effect": {"kind": "read"},
      "private_data": false,
      "untrusted_output": false
    }
  },
  "allowlists": {"domains": ["orders.example.com"]},
  "policies": {"approval": {}, "sensitive_operations": {}},
  "guardrails": {"input": [], "output": []},
  "memory": {}
}`

const (
	ordersRef = "ORDERS_TEST"
	endUser   = `{"customer_id":"customer-7731"}`
)

// The fixed first part of every HS256 token, which no surface may hold
// whichever token was minted.
var tokenHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

var issuedAt = time.Date(2026, 12, 18, 10, 0, 0, 987654321, time.UTC)

// recordingAdapter keeps every call it received. With quoteToken it fails
// with an error that holds the token, as a careless adapter could.
type recordingAdapter struct {
	calls      []tool.Call
	quoteToken bool
}

func (a *recordingAdapter) Call(_ context.Context, c tool.Call) (json.RawMessage, error) {
	a.calls = append(a.calls, c)
	if a.quoteToken {
		return nil, fmt.Errorf("401 from %s for the token %s", c.Binding.URL, c.Credential.Token)
	}
	return json.RawMessage(`{"status":"shipped"}`), nil
}

type oneBinding struct{ binding tool.Binding }

func (b oneBinding) Binding(context.Context, string, string, string, string) (tool.Binding, bool, error) {
	return b.binding, true, nil
}

type failingAppender struct{}

func (failingAppender) Append(context.Context, pgx.Tx, audit.Entry) (audit.Record, error) {
	return audit.Record{}, errors.New("the audit store is unavailable")
}

type fixture struct {
	t          *testing.T
	app        *pgxpool.Pool
	migrate    *pgxpool.Pool
	tenant     string
	agent      string
	env        map[string]string
	logs       *bytes.Buffer
	adapter    *recordingAdapter
	dispatcher *tool.Dispatcher
	request    tool.Request
}

// newFixture places one version of an agent in a tenant of its own and
// returns a dispatcher whose credentials come from an Issuer over the
// environment env. The request executes once env holds the key of ordersRef.
func newFixture(t *testing.T, appender audit.Appender) *fixture {
	t.Helper()
	f := &fixture{
		t:       t,
		app:     pool(t, config.EnvDatabaseURL),
		migrate: pool(t, config.EnvMigrateDatabaseURL),
		tenant:  unique("tenant"),
		agent:   unique("agent"),
		env:     map[string]string{},
		logs:    &bytes.Buffer{},
		adapter: &recordingAdapter{},
	}
	if appender == nil {
		appender = audit.NewStore(time.Now)
	}
	logger := slog.New(slog.NewJSONHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	issuer := NewIssuer(f.app, appender, NewEnvResolver(func(name string) string { return f.env[name] }),
		func() time.Time { return issuedAt }, logger)

	registry := tool.NewRegistry()
	if err := registry.Register("http", f.adapter); err != nil {
		t.Fatal(err)
	}
	f.dispatcher = tool.NewDispatcher(registry,
		oneBinding{tool.Binding{URL: "https://orders.example.com/tools/lookup_order", SecretRef: ordersRef}}, issuer)

	decoded, hash := f.placeVersion("Look the order up before answering.")
	f.request = tool.Request{
		Tenant:    f.tenant,
		Agent:     f.agent,
		Version:   hash,
		Run:       unique("run"),
		Step:      3,
		Set:       "test",
		EndUser:   json.RawMessage(endUser),
		Spec:      decoded,
		Tool:      "lookup_order",
		Arguments: json.RawMessage(`{"order_id":"A-1001"}`),
	}
	return f
}

// placeVersion stores a version of the agent with the migration role, as
// creation would, and returns its spec and its hash. Two instructions give
// two versions.
func (f *fixture) placeVersion(instructions string) (*spec.Spec, string) {
	f.t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(specTemplate), &doc); err != nil {
		f.t.Fatal(err)
	}
	doc["name"] = f.agent
	doc["instructions"] = instructions
	data, err := json.Marshal(doc)
	if err != nil {
		f.t.Fatal(err)
	}
	decoded, err := spec.Decode(data)
	if err != nil {
		f.t.Fatalf("the spec of the test: %v", err)
	}
	hash, err := decoded.Hash()
	if err != nil {
		f.t.Fatal(err)
	}
	stored, err := json.Marshal(decoded)
	if err != nil {
		f.t.Fatal(err)
	}
	ctx := context.Background()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO control.agents (tenant, name, created_at, created_by) VALUES ($1, $2, now(), 'test') ON CONFLICT DO NOTHING`,
			[]any{f.tenant, f.agent}},
		{`INSERT INTO control.versions (tenant, agent, hash, spec, created_at, created_by) VALUES ($1, $2, $3, $4, now(), 'test')`,
			[]any{f.tenant, f.agent, hash, stored}},
		{`INSERT INTO control.version_transitions (tenant, agent, hash, seq, to_state, actor, occurred_at) VALUES ($1, $2, $3, 1, 'draft', 'test', now())`,
			[]any{f.tenant, f.agent, hash}},
	} {
		if _, err := f.migrate.Exec(ctx, statement.sql, statement.args...); err != nil {
			f.t.Fatalf("place the version: %v", err)
		}
	}
	return decoded, hash
}

func (f *fixture) setKey(key string) { f.env[EnvSecretPrefix+ordersRef] = key }

func (f *fixture) dispatch() tool.Result {
	f.t.Helper()
	res, err := f.dispatcher.Dispatch(context.Background(), f.request)
	if err != nil {
		f.t.Fatalf("Dispatch: %v", err)
	}
	return res
}

type row struct {
	ID, Kind, Agent, Version, Run, Tool, Set string
	Step                                     int
	IssuedAt, ExpiresAt                      time.Time
}

func (f *fixture) rows() []row {
	f.t.Helper()
	rows, err := f.app.Query(context.Background(),
		`SELECT id, kind, agent, version, run, tool, binding_set, step, issued_at, expires_at
		   FROM control.credentials WHERE tenant = $1 ORDER BY issued_at, id`, f.tenant)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var c row
		err := r.Scan(&c.ID, &c.Kind, &c.Agent, &c.Version, &c.Run, &c.Tool, &c.Set, &c.Step, &c.IssuedAt, &c.ExpiresAt)
		return c, err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

type entry struct {
	Actor, Action string
	Refs, Digests map[string]string
}

func (f *fixture) entries() []entry {
	f.t.Helper()
	rows, err := f.app.Query(context.Background(),
		`SELECT actor, action, refs, digests FROM audit.entries WHERE tenant = $1 ORDER BY seq`, f.tenant)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (entry, error) {
		var e entry
		err := r.Scan(&e.Actor, &e.Action, &e.Refs, &e.Digests)
		return e, err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) wantNothingWritten() {
	f.t.Helper()
	if rows, entries := f.rows(), f.entries(); len(rows) != 0 || len(entries) != 0 {
		f.t.Errorf("the tenant holds %d credentials and %d audit entries, want none", len(rows), len(entries))
	}
}

// stored is everything the tenant holds in the two tables an issue writes,
// as text.
func (f *fixture) stored() string {
	f.t.Helper()
	var text string
	err := f.app.QueryRow(context.Background(),
		`SELECT coalesce((SELECT string_agg(row_to_json(c)::text, E'\n') FROM control.credentials c WHERE c.tenant = $1), '')
		     || E'\n' ||
		        coalesce((SELECT string_agg(row_to_json(e)::text, E'\n') FROM audit.entries e WHERE e.tenant = $1), '')`,
		f.tenant).Scan(&text)
	if err != nil {
		f.t.Fatal(err)
	}
	return text
}

func verify(token, key string, at time.Time) (jwt.MapClaims, error) {
	parsed, err := jwt.Parse(token, func(*jwt.Token) (any, error) { return []byte(key), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithIssuedAt(),
		jwt.WithIssuer("cursus"), jwt.WithTimeFunc(func() time.Time { return at }))
	if err != nil {
		return nil, err
	}
	return parsed.Claims.(jwt.MapClaims), nil
}

var ordersKey = strings.Repeat("orders-test-", 4)

func TestTheAdapterReceivesATokenSignedWithTheKeyOfTheBinding(t *testing.T) {
	f := newFixture(t, nil)
	f.setKey(ordersKey)
	res := f.dispatch()

	if res.Outcome != tool.OutcomeExecuted {
		t.Fatalf("outcome = %s, reason = %s (%s); want executed", res.Outcome, res.Reason, res.Detail)
	}
	if len(f.adapter.calls) != 1 {
		t.Fatalf("the adapter was called %d times, want once", len(f.adapter.calls))
	}
	token := f.adapter.calls[0].Credential.Token

	got, err := verify(token, ordersKey, issuedAt)
	if err != nil {
		t.Fatalf("the token does not verify with the key of the binding: %v", err)
	}
	issued := issuedAt.Truncate(time.Second)
	jti, _ := got["jti"].(string)
	want := jwt.MapClaims{
		"iss":      "cursus",
		"jti":      jti,
		"iat":      float64(issued.Unix()),
		"exp":      float64(issued.Add(60 * time.Second).Unix()),
		"tenant":   f.tenant,
		"agent":    f.agent,
		"version":  f.request.Version,
		"run":      f.request.Run,
		"step":     float64(3),
		"tool":     "lookup_order",
		"end_user": map[string]any{"customer_id": "customer-7731"},
	}
	if len(jti) != 32 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("claims = %v\n  want = %v", got, want)
	}

	if _, err := verify(token, "another-synthetic-key-0123456789abcdef", issuedAt); !errors.Is(err, jwt.ErrTokenSignatureInvalid) {
		t.Errorf("the token verified with another key: %v", err)
	}
	if _, err := verify(token, ordersKey, issued.Add(Lifetime-time.Second)); err != nil {
		t.Errorf("the token is refused inside its lifetime: %v", err)
	}
	if _, err := verify(token, ordersKey, issued.Add(Lifetime+time.Second)); !errors.Is(err, jwt.ErrTokenExpired) {
		t.Errorf("the token is accepted after its lifetime: %v", err)
	}

	rows := f.rows()
	if len(rows) != 1 {
		t.Fatalf("the tenant holds %d credentials, want one", len(rows))
	}
	wantRow := row{ID: jti, Kind: "run_token", Agent: f.agent, Version: f.request.Version, Run: f.request.Run,
		Tool: "lookup_order", Set: "test", Step: 3}
	gotRow := rows[0]
	if !gotRow.IssuedAt.Equal(issued) || !gotRow.ExpiresAt.Equal(issued.Add(60*time.Second)) {
		t.Errorf("the row states %s to %s, the token %s to %s", gotRow.IssuedAt, gotRow.ExpiresAt, issued, issued.Add(60*time.Second))
	}
	gotRow.IssuedAt, gotRow.ExpiresAt = time.Time{}, time.Time{}
	if gotRow != wantRow {
		t.Errorf("row = %+v\nwant = %+v", gotRow, wantRow)
	}

	entries := f.entries()
	if len(entries) != 1 {
		t.Fatalf("the tenant holds %d audit entries, want one", len(entries))
	}
	wantRefs := map[string]string{"credential": jti, "agent": f.agent, "version": f.request.Version,
		"run": f.request.Run, "step": "3", "tool": "lookup_order", "set": "test"}
	if e := entries[0]; e.Action != "credential.issued" || e.Actor != "control-plane" ||
		fmt.Sprint(e.Refs) != fmt.Sprint(wantRefs) || len(e.Digests) != 0 {
		t.Errorf("entry = %+v\nwant refs %v and no digest", e, wantRefs)
	}
	if _, err := audit.Verify(context.Background(), f.app); err != nil {
		t.Errorf("audit.Verify: %v", err)
	}
}

func TestARunWithoutEndUserClaimsGivesATokenWithoutThem(t *testing.T) {
	f := newFixture(t, nil)
	f.setKey(ordersKey)
	f.request.EndUser = nil
	if res := f.dispatch(); res.Outcome != tool.OutcomeExecuted {
		t.Fatalf("outcome = %s, reason = %s", res.Outcome, res.Reason)
	}
	got, err := verify(f.adapter.calls[0].Credential.Token, ordersKey, issuedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := got["end_user"]; present {
		t.Errorf("claims = %v, want no end_user", got)
	}
}

func TestACallEndsBeforeTheAdapterWhenItsKeyCannotBeUsed(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		reason tool.Reason
	}{
		{"a secret_ref that does not resolve", map[string]string{}, tool.ReasonNoSecret},
		{"a variable that is set and empty", map[string]string{EnvSecretPrefix + ordersRef: ""}, tool.ReasonNoSecret},
		{"the key of another reference", map[string]string{EnvSecretPrefix + "ORDERS_PRODUCTION": ordersKey}, tool.ReasonNoSecret},
		{"the reference without the prefix", map[string]string{ordersRef: ordersKey}, tool.ReasonNoSecret},
		{"a key of 31 bytes", map[string]string{EnvSecretPrefix + ordersRef: strings.Repeat("k", 31)}, tool.ReasonKeyTooShort},
		{"a key of one byte", map[string]string{EnvSecretPrefix + ordersRef: "k"}, tool.ReasonKeyTooShort},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.env = tc.env
			res := f.dispatch()

			if res.Outcome != tool.OutcomeFailed || res.Reason != tc.reason {
				t.Errorf("outcome = %s, reason = %s; want failed, %s", res.Outcome, res.Reason, tc.reason)
			}
			if len(f.adapter.calls) != 0 || res.Output != nil {
				t.Errorf("calls = %d, output = %s; want none", len(f.adapter.calls), res.Output)
			}
			if res.Detail == "" || strings.Contains(res.Detail, ordersRef) {
				t.Errorf("detail = %q, want a text that does not name the secret reference", res.Detail)
			}
			f.wantNothingWritten()
			if logged := f.logs.String(); !strings.Contains(logged, string(tc.reason)) || !strings.Contains(logged, ordersRef) {
				t.Errorf("the log does not name the reason and the reference: %s", logged)
			}
		})
	}

	t.Run("a key of 32 bytes is accepted", func(t *testing.T) {
		f := newFixture(t, nil)
		f.setKey(strings.Repeat("k", 32))
		if res := f.dispatch(); res.Outcome != tool.OutcomeExecuted || len(f.adapter.calls) != 1 {
			t.Errorf("outcome = %s, reason = %s, calls = %d", res.Outcome, res.Reason, len(f.adapter.calls))
		}
	})
}

func TestTokensOfTwoVersionsCarryEachItsOwnHash(t *testing.T) {
	f := newFixture(t, nil)
	f.setKey(ordersKey)
	first := f.request.Version
	f.dispatch()

	secondSpec, second := f.placeVersion("Look the order up, then answer in one sentence.")
	if second == first {
		t.Fatal("the two versions of the test have one hash")
	}
	f.request.Spec, f.request.Version = secondSpec, second
	f.dispatch()

	if len(f.adapter.calls) != 2 {
		t.Fatalf("the adapter was called %d times, want twice", len(f.adapter.calls))
	}
	for i, want := range []string{first, second} {
		got, err := verify(f.adapter.calls[i].Credential.Token, ordersKey, issuedAt)
		if err != nil {
			t.Fatal(err)
		}
		if got["version"] != want {
			t.Errorf("token %d carries the version %v, want %s", i+1, got["version"], want)
		}
	}
	rows := f.rows()
	if len(rows) != 2 || rows[0].Version == rows[1].Version {
		t.Errorf("rows = %+v, want one for each version", rows)
	}
}

func TestEveryIssueIsACredentialOfItsOwn(t *testing.T) {
	f := newFixture(t, nil)
	f.setKey(ordersKey)
	first, retried := f.dispatch(), f.dispatch()

	if first.IdempotencyKey != retried.IdempotencyKey {
		t.Errorf("a dispatch that is retried carries another key")
	}
	rows := f.rows()
	if len(rows) != 2 || rows[0].ID == rows[1].ID || len(f.entries()) != 2 {
		t.Errorf("rows = %+v, entries = %d; want two credentials and two entries", rows, len(f.entries()))
	}
	if a, b := f.adapter.calls[0].Credential.Token, f.adapter.calls[1].Credential.Token; a == b {
		t.Errorf("two issues gave one token")
	}
}

func TestAFailedAuditAppendLeavesNoCredential(t *testing.T) {
	f := newFixture(t, failingAppender{})
	f.setKey(ordersKey)
	res, err := f.dispatcher.Dispatch(context.Background(), f.request)

	if err == nil {
		t.Errorf("Dispatch returned the result %+v, want an error the caller retries", res)
	}
	if len(f.adapter.calls) != 0 {
		t.Errorf("the adapter was called without a recorded credential")
	}
	f.wantNothingWritten()
}

func TestAVersionThatWasNeverCreatedGetsNoCredential(t *testing.T) {
	f := newFixture(t, nil)
	f.setKey(ordersKey)
	f.request.Version = "sha256:" + strings.Repeat("0", 64)
	if _, err := f.dispatcher.Dispatch(context.Background(), f.request); err == nil {
		t.Errorf("a credential was issued for a version the registry does not hold")
	}
	if len(f.adapter.calls) != 0 {
		t.Errorf("the adapter was called")
	}
	f.wantNothingWritten()
}

func TestTheKeyAndTheTokenAppearNowhere(t *testing.T) {
	canary := "canary-key-" + unique("k") + "-0123456789abcdef"
	short := canary[:31]

	cases := []struct {
		name     string
		appender audit.Appender
		key      string
		quote    bool
		executed bool
	}{
		{name: "an executed call", key: canary, executed: true},
		{name: "an adapter whose error quotes the token", key: canary, quote: true},
		{name: "a key that is too short", key: short},
		{name: "a secret_ref that does not resolve"},
		{name: "a failed audit append", appender: failingAppender{}, key: canary},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.appender)
			if tc.key != "" {
				f.setKey(tc.key)
			}
			f.adapter.quoteToken = tc.quote
			res, err := f.dispatcher.Dispatch(context.Background(), f.request)
			if tc.executed != (res.Outcome == tool.OutcomeExecuted) {
				t.Fatalf("outcome = %q, reason = %s, err = %v", res.Outcome, res.Reason, err)
			}

			encoded, jerr := json.Marshal(res)
			if jerr != nil {
				t.Fatal(jerr)
			}
			surfaces := map[string]string{
				"the dispatch result": fmt.Sprintf("%+v\n%#v\n%s", res, res, encoded),
				"the log":             f.logs.String(),
				"the stored rows":     f.stored(),
			}
			if err != nil {
				surfaces["the error"] = fmt.Sprintf("%v\n%+v\n%#v", err, err, err)
			}
			secrets := map[string]string{"the header of a token": tokenHeader, "the end-user claims": "customer-7731"}
			if tc.key != "" {
				secrets["the key"] = tc.key
			}
			for _, call := range f.adapter.calls {
				token := call.Credential.Token
				secrets["the token"] = token
				secrets["the signature of the token"] = token[strings.LastIndex(token, ".")+1:]
				surfaces["the call as printed"] = fmt.Sprintf("%v\n%+v\n%#v", call, call, call)
			}
			if (len(f.adapter.calls) == 1) != (tc.executed || tc.quote) {
				t.Errorf("the adapter was called %d times", len(f.adapter.calls))
			}
			for what, secret := range secrets {
				for where, text := range surfaces {
					if strings.Contains(text, secret) {
						t.Errorf("%s holds %s: %s", where, what, text)
					}
				}
			}
		})
	}
}

func TestTheApplicationRoleCannotChangeACredential(t *testing.T) {
	f := newFixture(t, nil)
	f.setKey(ordersKey)
	f.dispatch()

	for _, statement := range []string{
		`UPDATE control.credentials SET expires_at = expires_at + interval '1 day' WHERE tenant = $1`,
		`DELETE FROM control.credentials WHERE tenant = $1`,
	} {
		_, err := f.app.Exec(context.Background(), statement, f.tenant)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("%s: err = %v, want SQLSTATE 42501", statement, err)
		}
	}
	_, err := f.app.Exec(context.Background(), `TRUNCATE control.credentials`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Errorf("TRUNCATE: err = %v, want SQLSTATE 42501", err)
	}
	if len(f.rows()) != 1 {
		t.Errorf("the credential of the test is gone")
	}
}

func TestEnvResolverReadsTheVariableOfTheReference(t *testing.T) {
	env := map[string]string{"CURSUS_SECRET_ORDERS_TEST": ordersKey, "CURSUS_SECRET_EMPTY": ""}
	r := NewEnvResolver(func(name string) string { return env[name] })

	key, found, err := r.Resolve(context.Background(), "ORDERS_TEST")
	if err != nil || !found || string(key) != ordersKey {
		t.Errorf("ORDERS_TEST: key = %q, found = %v, err = %v", key, found, err)
	}
	for _, ref := range []string{"ORDERS_PRODUCTION", "EMPTY", "CURSUS_SECRET_ORDERS_TEST", ""} {
		if key, found, err := r.Resolve(context.Background(), ref); err != nil || found || key != nil {
			t.Errorf("%q: key = %q, found = %v, err = %v; want nothing", ref, key, found, err)
		}
	}
}
