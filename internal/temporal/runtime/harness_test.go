package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/jackc/pgx/v5/pgxpool"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/binding"
	"github.com/AndersonMonteiro/cursus/internal/config"
	"github.com/AndersonMonteiro/cursus/internal/credential"
	"github.com/AndersonMonteiro/cursus/internal/guardrail"
	"github.com/AndersonMonteiro/cursus/internal/model"
	"github.com/AndersonMonteiro/cursus/internal/model/fake"
	"github.com/AndersonMonteiro/cursus/internal/run"
	"github.com/AndersonMonteiro/cursus/internal/spec"
	"github.com/AndersonMonteiro/cursus/internal/temporal"
	"github.com/AndersonMonteiro/cursus/internal/tool"
)

// Nothing a run writes can be deleted, so every test works in a tenant, on
// an agent, and on a task queue of its own.

func env(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not set in CI", name)
		}
		t.Skipf("%s is not set; run the tests with `make test`", name)
	}
	return value
}

func pool(t *testing.T, name string) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), env(t, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	t.Cleanup(p.Close)
	return p
}

func unique(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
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

// The two strings a model must never be sent: the reference to the key of a
// binding and the credential of a call.
const (
	secretRef       = "ORDERS_TEST_KEY"
	credentialToken = "synthetic-credential-of-the-call"
)

// recordingCredentials is the source of credentials of the tests. With
// reason set, it issues nothing and ends every call with it.
type recordingCredentials struct {
	mu       sync.Mutex
	requests []tool.Request
	reason   tool.Reason
}

func (c *recordingCredentials) Credential(_ context.Context, r tool.Request, _ tool.Binding) (tool.Credential, error) {
	c.mu.Lock()
	c.requests = append(c.requests, r)
	c.mu.Unlock()
	if c.reason != "" {
		return tool.Credential{}, &tool.CredentialError{Reason: c.reason}
	}
	return tool.Credential{Token: credentialToken}, nil
}

func (c *recordingCredentials) received() []tool.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]tool.Request(nil), c.requests...)
}

// bindingKey is the key the reference of the test bindings resolves to when
// a test composes the issuer of run tokens.
var bindingKey = strings.Repeat("orders-test-", 4)

func secretOfTheBindings(name string) string {
	if name == credential.EnvSecretPrefix+secretRef {
		return bindingKey
	}
	return ""
}

// recordingAdapter is the adapter of the tests. With held set, its first
// call waits until release is closed or its context ends.
type recordingAdapter struct {
	mu      sync.Mutex
	calls   []tool.Call
	answers map[string]string
	held    bool
	entered chan struct{}
	release chan struct{}
}

func newAdapter() *recordingAdapter {
	return &recordingAdapter{
		answers: map[string]string{
			"lookup_order": `{"status":"shipped-CANARY-RESULT","total":1200}`,
			"refund_order": `{"refund_id":"R-1"}`,
		},
		entered: make(chan struct{}, 16),
		release: make(chan struct{}),
	}
}

func (a *recordingAdapter) Call(ctx context.Context, c tool.Call) (json.RawMessage, error) {
	a.mu.Lock()
	a.calls = append(a.calls, c)
	wait := a.held
	a.held = false
	answer := a.answers[c.Name]
	a.mu.Unlock()
	a.entered <- struct{}{}
	if wait {
		select {
		case <-a.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return json.RawMessage(answer), nil
}

func (a *recordingAdapter) received() []tool.Call {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]tool.Call(nil), a.calls...)
}

const specTemplate = `{
  "format": "cursus.agent/v1",
  "name": "%s",
  "task": {"description": "Answers questions about orders.", "success_criterion": "The answer states the status of the order."},
  "instructions": "Look the order up before answering.",
  "run": {"shape": "task"},
  "model": {"provider": "example", "id": "example-model-2026-01-01", "parameters": {"max_tokens": 512}},
  "risk_tier": "medium",
  "untrusted_inputs": ["run_input"],
  "budgets": {"max_steps": %d, "max_cost": {"amount": %d, "currency": "USD"}},
  "tools": {
    "lookup_order": {
      "type": "http",
      "description": "Reads one order by its identifier.",
      "input_schema": {"type": "object", "properties": {"order_id": {"type": "string", "maxLength": 64}}, "required": ["order_id"]},
      "output_schema": {"type": "object", "properties": {"status": {"type": "string"}, "total": {"type": "integer"}}, "required": ["status", "total"]},
      "effect": {"kind": "read", "resources": [{"type": "order", "pointer": "/order_id"}]},
      "private_data": true,
      "untrusted_output": false
    },
    "refund_order": {
      "type": "http",
      "description": "Refunds part or all of one order.",
      "input_schema": {"type": "object", "properties": {"order_id": {"type": "string", "maxLength": 64}, "amount": {"type": "integer"}, "currency": {"type": "string"}}, "required": ["order_id", "amount", "currency"]},
      "output_schema": {"type": "object", "properties": {"refund_id": {"type": "string"}}, "required": ["refund_id"]},
      "effect": {"kind": "write", "sensitive": {"quantity": "/amount", "unit": {"pointer": "/currency"}}, "resources": [{"type": "order", "pointer": "/order_id"}]},
      "private_data": false,
      "untrusted_output": false
    }
  },
  "allowlists": {"domains": ["orders.example.com"]},
  "policies": {"approval": {}, "sensitive_operations": {}},
  "guardrails": {"input": [], "output": []},
  "memory": {}
}`

type setup struct {
	maxSteps int64
	maxCost  int64
	turns    []fake.Turn
	// noProvider leaves the provider of the spec without a registration.
	noProvider bool
	// noWorker leaves the task queue without a worker, so the test drives
	// the loop itself.
	noWorker bool
	// credentialReason makes the source of credentials end every call with it.
	credentialReason tool.Reason
	// issuer composes the issuer of run tokens, as the worker does, in place
	// of the source of the tests.
	issuer bool
	// address is the engine the API and the worker use, when it is not the
	// one of the environment.
	address string
}

type harness struct {
	t        *testing.T
	app      *pgxpool.Pool
	migrate  *pgxpool.Pool
	sdk      client.Client
	queue    string
	tenant   string
	agent    string
	hash     string
	provider *fake.Provider
	adapter  *recordingAdapter
	asked    *recordingCredentials
	loop     *run.Loop
	starter  *temporal.Starter
	handler  http.Handler
	worker   *Worker
	logs     *bytes.Buffer
}

func testOptions() Options {
	return Options{
		RecordTimeout:    5 * time.Second,
		ModelTimeout:     5 * time.Second,
		ModelAttempts:    3,
		ToolTimeout:      3 * time.Second,
		RetryInterval:    100 * time.Millisecond,
		MaxRetryInterval: 500 * time.Millisecond,
	}
}

func newHarness(t *testing.T, s setup) *harness {
	t.Helper()
	app, migrate := pool(t, config.EnvDatabaseURL), pool(t, config.EnvMigrateDatabaseURL)
	address, namespace := env(t, config.EnvTemporalAddress), env(t, config.EnvTemporalNamespace)
	if s.address != "" {
		address = s.address
	}
	if s.maxSteps == 0 {
		s.maxSteps = 6
	}
	if s.maxCost == 0 {
		s.maxCost = 200
	}
	h := &harness{
		t: t, app: app, migrate: migrate,
		queue: unique("queue"), tenant: unique("tenant"), agent: unique("agent"),
		adapter: newAdapter(), asked: &recordingCredentials{reason: s.credentialReason}, logs: &bytes.Buffer{},
	}
	logger := slog.New(slog.NewTextHandler(&lockedWriter{w: h.logs}, nil))

	// The identity is fixed so that a history kept as a fixture names no machine.
	sdk, err := client.NewLazyClient(client.Options{HostPort: address, Namespace: namespace, Identity: "cursus-test",
		Logger: discardLogger{}})
	if err != nil {
		t.Fatalf("temporal client: %v", err)
	}
	t.Cleanup(sdk.Close)
	h.sdk = sdk

	h.hash = h.placeVersion(s.maxSteps, s.maxCost)
	for _, name := range []string{"lookup_order", "refund_order"} {
		h.placeBinding(name, "https://orders.example.com/tools/"+name)
	}

	providers := model.NewRegistry()
	if len(s.turns) > 0 {
		h.provider = fake.New(fake.Script{Format: fake.Format, Turns: s.turns}, fake.WithCanaries(secretRef, credentialToken))
	}
	if h.provider != nil && !s.noProvider {
		if err := providers.Register("example", h.provider); err != nil {
			t.Fatal(err)
		}
	}
	adapters := tool.NewRegistry()
	if err := adapters.Register("http", h.adapter); err != nil {
		t.Fatal(err)
	}
	bindings := binding.NewSource(app)
	appender := audit.NewStore(time.Now)
	var credentials tool.Credentials = h.asked
	if s.issuer {
		credentials = credential.NewIssuer(app, appender, credential.NewEnvResolver(secretOfTheBindings), time.Now, logger)
	}
	store := run.New(app, appender, time.Now, logger)
	h.loop = run.NewLoop(store, providers, guardrail.Pipeline{}, tool.NewDispatcher(adapters, bindings, credentials), bindings, run.RefuseSensitive{})

	h.starter = temporal.NewStarter(sdk, h.queue)
	mux := http.NewServeMux()
	run.NewAPI(store, h.starter, 2*time.Second).Routes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		apierror.Write(w, http.StatusNotFound, apierror.CodeNotFound, "no such path")
	})
	h.handler = auth.Authenticate(tokenVerifier{}, logger)(mux)

	if !s.noWorker {
		h.worker = h.startWorker()
	}
	t.Cleanup(func() { close(h.adapter.release) })
	return h
}

func (h *harness) startWorker() *Worker {
	h.t.Helper()
	logger := slog.New(slog.NewTextHandler(&lockedWriter{w: h.logs}, nil))
	w := NewWorker(h.sdk, h.queue, h.loop, logger, testOptions())
	if err := w.Start(); err != nil {
		h.t.Fatalf("start the worker: %v", err)
	}
	h.t.Cleanup(w.Stop)
	return w
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

type discardLogger struct{}

func (discardLogger) Debug(string, ...any) {}
func (discardLogger) Info(string, ...any)  {}
func (discardLogger) Warn(string, ...any)  {}
func (discardLogger) Error(string, ...any) {}

func (h *harness) placeVersion(maxSteps, maxCost int64) string {
	h.t.Helper()
	decoded, err := spec.Decode(fmt.Appendf(nil, specTemplate, h.agent, maxSteps, maxCost))
	if err != nil {
		h.t.Fatalf("the spec of the test: %v", err)
	}
	if _, err := spec.NewValidator().Validate(decoded); err != nil {
		h.t.Fatalf("the spec of the test: %v", err)
	}
	hash, err := decoded.Hash()
	if err != nil {
		h.t.Fatal(err)
	}
	stored, err := json.Marshal(decoded)
	if err != nil {
		h.t.Fatal(err)
	}
	ctx := context.Background()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO control.agents (tenant, name, created_at, created_by) VALUES ($1, $2, now(), 'test')`,
			[]any{h.tenant, h.agent}},
		{`INSERT INTO control.versions (tenant, agent, hash, spec, created_at, created_by) VALUES ($1, $2, $3, $4, now(), 'test')`,
			[]any{h.tenant, h.agent, hash, stored}},
		{`INSERT INTO control.version_transitions (tenant, agent, hash, seq, to_state, actor, occurred_at) VALUES ($1, $2, $3, 1, 'draft', 'test', now())`,
			[]any{h.tenant, h.agent, hash}},
	} {
		if _, err := h.migrate.Exec(ctx, statement.sql, statement.args...); err != nil {
			h.t.Fatalf("place the version: %v", err)
		}
	}
	return hash
}

func (h *harness) placeBinding(name, address string) {
	h.t.Helper()
	_, err := h.migrate.Exec(context.Background(), `INSERT INTO control.bindings (tenant, agent, binding_set, tool, revision, removed, url, secret_ref, created_at, created_by)
		VALUES ($1, $2, 'test', $3, 1, false, $4, $5, now(), 'test')`, h.tenant, h.agent, name, address, secretRef)
	if err != nil {
		h.t.Fatalf("place the binding: %v", err)
	}
}

func (h *harness) do(method, path string, payload any) *httptest.ResponseRecorder {
	h.t.Helper()
	var reader io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			h.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Authorization", "Bearer "+h.tenant+"|billing-service|client_service")
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

const endUserClaims = `{"customer":"C-77-CANARY-CLAIM"}`

// start records a run through the API, which starts its workflow.
func (h *harness) start(input any) string {
	h.t.Helper()
	return h.startWith(map[string]any{"input": input, "end_user": json.RawMessage(endUserClaims)})
}

func (h *harness) startWith(body map[string]any) string {
	h.t.Helper()
	rec := h.do(http.MethodPost, "/v1/agents/"+h.agent+"/versions/"+h.hash+"/runs", body)
	if rec.Code != http.StatusAccepted {
		h.t.Fatalf("start: status = %d; body %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Run string `json:"run"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Run == "" {
		h.t.Fatalf("start: body %s", rec.Body.String())
	}
	return out.Run
}

type shownResource struct {
	Type string `json:"type"`
	Ref  string `json:"ref"`
}

type shownStep struct {
	Step       int             `json:"step"`
	Kind       string          `json:"kind"`
	Outcome    string          `json:"outcome"`
	Reason     *string         `json:"reason"`
	StartedAt  time.Time       `json:"started_at"`
	EndedAt    time.Time       `json:"ended_at"`
	Tool       *string         `json:"tool"`
	ToolType   *string         `json:"tool_type"`
	Effect     *string         `json:"effect"`
	BindingSet *string         `json:"binding_set"`
	Host       *string         `json:"host"`
	Resources  []shownResource `json:"resources"`
}

type shownRun struct {
	Run    string  `json:"run"`
	State  string  `json:"state"`
	Reason *string `json:"reason"`
	Result *string `json:"result"`
	Usage  struct {
		ModelCalls   int64 `json:"model_calls"`
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage"`
	Cost struct {
		Micros   int64   `json:"micros"`
		Currency *string `json:"currency"`
	} `json:"cost"`
	Steps []shownStep `json:"steps"`
}

func (h *harness) get(id string) shownRun {
	h.t.Helper()
	rec := h.do(http.MethodGet, "/v1/runs/"+id, nil)
	if rec.Code != http.StatusOK {
		h.t.Fatalf("GET the run: status = %d; body %s", rec.Code, rec.Body.String())
	}
	var out shownRun
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		h.t.Fatalf("GET the run: %v; body %s", err, rec.Body.String())
	}
	return out
}

// wait polls the API until the run reaches a final state.
func (h *harness) wait(id string) shownRun {
	h.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		shown := h.get(id)
		switch shown.State {
		case run.StateCompleted, run.StateStopped, run.StateFailed:
			return shown
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("the run is still %s after a minute; worker log:\n%s", shown.State, h.logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (h *harness) wantEnd(shown shownRun, state, reason string) {
	h.t.Helper()
	got := ""
	if shown.Reason != nil {
		got = *shown.Reason
	}
	if shown.State != state || got != reason {
		h.t.Fatalf("the run ended %s with reason %q, want %s with %q; worker log:\n%s", shown.State, got, state, reason, h.logs.String())
	}
}

func text(p *string) string {
	if p == nil {
		return "<absent>"
	}
	return *p
}

type auditEntry struct {
	Actor   string
	Action  string
	Refs    map[string]string
	Digests map[string]string
}

func (h *harness) auditEntries() []auditEntry {
	h.t.Helper()
	rows, err := h.app.Query(context.Background(),
		`SELECT actor, action, refs, digests FROM audit.entries WHERE tenant = $1 ORDER BY seq`, h.tenant)
	if err != nil {
		h.t.Fatal(err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (auditEntry, error) {
		var e auditEntry
		err := row.Scan(&e.Actor, &e.Action, &e.Refs, &e.Digests)
		return e, err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return entries
}

func (h *harness) actions() []string {
	var out []string
	for _, e := range h.auditEntries() {
		out = append(out, e.Action)
	}
	return out
}

var runTables = []string{
	"control.runs", "control.run_transitions", "control.run_model_calls",
	"control.run_steps", "control.run_step_resources", "control.run_content", "audit.entries",
}

func (h *harness) count() map[string]int {
	h.t.Helper()
	out := map[string]int{}
	for _, table := range runTables {
		var n int
		if err := h.app.QueryRow(context.Background(), `SELECT count(*) FROM `+table+` WHERE tenant = $1`, h.tenant).Scan(&n); err != nil {
			h.t.Fatalf("count %s: %v", table, err)
		}
		out[table] = n
	}
	return out
}

func (h *harness) verifyAudit() {
	h.t.Helper()
	if _, err := audit.Verify(context.Background(), h.app); err != nil {
		h.t.Errorf("audit.Verify: %v", err)
	}
}

// history returns the events of the workflow of a run.
func (h *harness) history(id string) *historypb.History {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var history historypb.History
	iter := h.sdk.GetWorkflowHistory(ctx, id, "", false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for iter.HasNext() {
		event, err := iter.Next()
		if err != nil {
			h.t.Fatalf("read the history: %v", err)
		}
		history.Events = append(history.Events, event)
	}
	return &history
}

// waitClosed waits for the workflow itself to end, which is after the run
// reached its final state.
func (h *harness) waitClosed(id string) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := h.sdk.GetWorkflow(ctx, id, "").Get(ctx, nil); err != nil {
		h.t.Fatalf("the workflow of the run failed: %v", err)
	}
}

func toolCall(id, name, arguments string) model.ToolCall {
	return model.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(arguments)}
}

var (
	turnUsage = model.Usage{InputTokens: 100, OutputTokens: 20, CacheCreationTokens: 3, CacheReadTokens: 7}
	turnCost  = model.Cost{Micros: 250, Currency: "USD"}
)

func callsTurn(calls ...model.ToolCall) fake.Turn {
	turn := fake.Turn{StopReason: model.StopToolUse, Usage: turnUsage, Cost: turnCost, RequestID: "req-synthetic"}
	for i := range calls {
		turn.Blocks = append(turn.Blocks, model.Block{Kind: model.BlockToolCall, ToolCall: &calls[i]})
	}
	return turn
}

func answerTurn(answer string) fake.Turn {
	return fake.Turn{StopReason: model.StopEndTurn, Usage: turnUsage, Cost: turnCost, RequestID: "req-synthetic",
		Blocks: []model.Block{{Kind: model.BlockText, Text: answer}}}
}
