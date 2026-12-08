package registry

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
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/config"
	"github.com/AndersonMonteiro/cursus/internal/lifecycle"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// Nothing in the control schema or the audit log can be deleted, so every
// test works in a tenant and on agents of its own and asserts on those.

func pool(t *testing.T, env string) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(env)
	if url == "" {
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
	app := pool(t, config.EnvDatabaseURL)
	migrate := pool(t, config.EnvMigrateDatabaseURL)
	if appender == nil {
		appender = audit.NewStore(time.Now)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := New(app, appender, spec.NewValidator(), time.Now, logger)
	mux := http.NewServeMux()
	reg.Routes(mux)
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

// do sends a request. body is nil, raw JSON, or a value to marshal.
func (s *server) do(method, path, tok string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case json.RawMessage:
		reader = bytes.NewReader(b)
	case []byte:
		reader = bytes.NewReader(b)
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

func fixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// specNamed returns the three-legs fixture with its name changed and edit
// applied to the top-level object.
func specNamed(t *testing.T, name string, edit func(map[string]any)) json.RawMessage {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(fixture(t, "three_legs.json"), &doc); err != nil {
		t.Fatal(err)
	}
	doc["name"] = name
	if edit != nil {
		edit(doc)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type body map[string]any

func createBody(t *testing.T, agent string) body {
	t.Helper()
	return body{
		"spec":          specNamed(t, agent, nil),
		"threat_model":  fixture(t, "threat_model.json"),
		"design_record": fixture(t, "design_record.json"),
	}
}

func versionsPath(agent string) string { return "/v1/agents/" + agent + "/versions" }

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
		Faults  []struct {
			Path    string `json:"path"`
			Message string `json:"message"`
		} `json:"faults"`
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

// create makes a first version of a new agent and returns its name and the
// response.
func (s *server) create(t *testing.T) (string, versionResponse) {
	t.Helper()
	agent := unique("agent")
	rec := s.do(http.MethodPost, versionsPath(agent), s.author, createBody(t, agent))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: status = %d, body %s", rec.Code, rec.Body.String())
	}
	return agent, decode[versionResponse](t, rec)
}

type counts struct {
	agents, versions, documents, transitions, audit int
}

// count reads how many rows the tenant holds in each table.
func (s *server) count() counts {
	s.t.Helper()
	ctx := context.Background()
	var c counts
	for table, dst := range map[string]*int{
		"control.agents":              &c.agents,
		"control.versions":            &c.versions,
		"control.version_documents":   &c.documents,
		"control.version_transitions": &c.transitions,
		"audit.entries":               &c.audit,
	} {
		if err := s.app.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE tenant = $1`, s.tenant).Scan(dst); err != nil {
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

// placeState inserts a transition with the migration role, which is how the
// tests reach states no endpoint produces yet.
func (s *server) placeState(t *testing.T, agent, hash string, to lifecycle.State) {
	t.Helper()
	ctx := context.Background()
	var seq int32
	var from string
	err := s.migrate.QueryRow(ctx,
		`SELECT seq, to_state FROM control.version_transitions WHERE tenant = $1 AND agent = $2 AND hash = $3 ORDER BY seq DESC LIMIT 1`,
		s.tenant, agent, hash).Scan(&seq, &from)
	if err != nil {
		t.Fatalf("read the latest transition: %v", err)
	}
	_, err = s.migrate.Exec(ctx,
		`INSERT INTO control.version_transitions (tenant, agent, hash, seq, from_state, to_state, actor, reason, occurred_at)
		 VALUES ($1, $2, $3, $4, $5, $6, 'test', NULL, now())`,
		s.tenant, agent, hash, seq+1, from, string(to))
	if err != nil {
		t.Fatalf("place the version in %s: %v", to, err)
	}
}

type auditEntry struct {
	Actor   string
	Action  string
	Refs    map[string]string
	Digests map[string]string
}

func (s *server) auditEntries(t *testing.T, hash string) []auditEntry {
	t.Helper()
	rows, err := s.app.Query(context.Background(),
		`SELECT actor, action, refs, digests FROM audit.entries WHERE tenant = $1 AND refs->>'version' = $2 ORDER BY seq`,
		s.tenant, hash)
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

func digestOf(t *testing.T, data json.RawMessage, kind string) string {
	t.Helper()
	var digest string
	var err error
	switch kind {
	case kindThreatModel:
		var m *spec.ThreatModel
		if m, err = spec.DecodeThreatModel(data); err == nil {
			digest, err = m.Digest()
		}
	default:
		var r *spec.DesignRecord
		if r, err = spec.DecodeDesignRecord(data); err == nil {
			digest, err = r.Digest()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// --- creation ---------------------------------------------------------------

func TestCreateReturnsTheVersionInDraftAndRecordsIt(t *testing.T) {
	s := newServer(t, nil)
	before := s.count()
	agent := unique("agent")

	rec := s.do(http.MethodPost, versionsPath(agent), s.author, createBody(t, agent))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	v := decode[versionResponse](t, rec)

	decoded, err := spec.Decode(specNamed(t, agent, nil))
	if err != nil {
		t.Fatal(err)
	}
	wantHash, _ := decoded.Hash()
	if v.Hash != wantHash || v.State != lifecycle.StateDraft || v.CreatedBy != "author-1" || v.Agent != agent {
		t.Errorf("version = %+v, want hash %s in draft by author-1", v, wantHash)
	}
	if v.ThreatModel.Digest != digestOf(t, fixture(t, "threat_model.json"), kindThreatModel) || v.ThreatModel.Revision != 1 {
		t.Errorf("threat model = %+v", v.ThreatModel)
	}
	if v.DesignRecord.Digest != digestOf(t, fixture(t, "design_record.json"), kindDesignRecord) || v.DesignRecord.Revision != 1 {
		t.Errorf("design record = %+v", v.DesignRecord)
	}
	if v.Supersedes != nil || v.ChangeReason != nil {
		t.Errorf("a first version carries supersedes %v and change_reason %v", v.Supersedes, v.ChangeReason)
	}
	if stored, err := spec.Decode(v.Spec); err != nil {
		t.Errorf("the returned spec does not decode: %v", err)
	} else if h, _ := stored.Hash(); h != wantHash {
		t.Errorf("the returned spec hashes to %s, want %s", h, wantHash)
	}

	after := s.count()
	if want := (counts{before.agents + 1, before.versions + 1, before.documents + 2, before.transitions + 1, before.audit + 1}); after != want {
		t.Errorf("rows after creation %+v, want %+v", after, want)
	}
	entries := s.auditEntries(t, v.Hash)
	if len(entries) != 1 || entries[0].Action != actionCreated || entries[0].Actor != "author-1" ||
		entries[0].Refs["agent"] != agent || entries[0].Digests["spec"] != v.Hash ||
		entries[0].Digests["threat_model"] != v.ThreatModel.Digest || entries[0].Digests["design_record"] != v.DesignRecord.Digest {
		t.Errorf("audit entries = %+v", entries)
	}
}

func TestDryRunChecksWhatItIsSentAndWritesNothing(t *testing.T) {
	s := newServer(t, nil)
	agent := unique("agent")
	before := s.count()

	rec := s.do(http.MethodPost, versionsPath(agent)+"?dry_run=true", s.author, body{"spec": specNamed(t, agent, nil)})
	if rec.Code != http.StatusOK {
		t.Fatalf("spec alone: status = %d, body %s", rec.Code, rec.Body.String())
	}
	alone := decode[dryRunResponse](t, rec)
	if alone.DocumentsChecked || !strings.HasPrefix(alone.Hash, "sha256:") {
		t.Errorf("spec alone: %+v", alone)
	}
	if !alone.Legs.PrivateData.Present || !alone.Legs.UntrustedInput.Present || !alone.Legs.Outbound.Present ||
		alone.Legs.Outbound.Tools[0] != "send_email" || alone.Legs.UntrustedInput.Inputs[0] != "run_input" {
		t.Errorf("legs = %+v", alone.Legs)
	}

	for _, value := range []string{"1", "TRUE", "false", "yes"} {
		wantError(t, s.do(http.MethodPost, versionsPath(agent)+"?dry_run="+value, s.author, createBody(t, agent)), http.StatusBadRequest, "invalid_body")
	}

	rec = s.do(http.MethodPost, versionsPath(agent)+"?dry_run=true", s.author, createBody(t, agent))
	if rec.Code != http.StatusOK {
		t.Fatalf("with documents: status = %d, body %s", rec.Code, rec.Body.String())
	}
	if with := decode[dryRunResponse](t, rec); !with.DocumentsChecked || with.Hash != alone.Hash {
		t.Errorf("with documents: %+v", with)
	}

	b := createBody(t, agent)
	b["threat_model"] = json.RawMessage(`{"format":"cursus.threat-model/v1","threats":[]}`)
	rec = s.do(http.MethodPost, versionsPath(agent)+"?dry_run=true", s.author, b)
	wantError(t, rec, http.StatusUnprocessableEntity, "invalid_threat_model")

	s.wantNothingWritten(t, before)
	if rec := s.do(http.MethodGet, "/v1/agents/"+agent, s.author, nil); rec.Code != http.StatusNotFound {
		t.Errorf("the agent exists after a dry run: %d", rec.Code)
	}
}

func TestCreateRefusesWithNothingWritten(t *testing.T) {
	s := newServer(t, nil)
	other := token(s.tenant, "owner-2", "owner")

	cases := map[string]struct {
		token  string
		edit   func(agent string, b body) body
		path   func(agent string) string
		status int
		code   string
		fault  string
	}{
		"without a threat model": {
			edit:   func(_ string, b body) body { delete(b, "threat_model"); return b },
			status: http.StatusBadRequest, code: "invalid_body",
		},
		"without a design record": {
			edit:   func(_ string, b body) body { delete(b, "design_record"); return b },
			status: http.StatusBadRequest, code: "invalid_body",
		},
		"from another role": {
			token:  other,
			status: http.StatusForbidden, code: "forbidden",
		},
		"spec that fails validation": {
			edit: func(agent string, b body) body {
				b["spec"] = specNamed(t, agent, func(d map[string]any) { d["risk_tier"] = "medium" })
				return b
			},
			status: http.StatusUnprocessableEntity, code: "invalid_spec", fault: "/risk_tier",
		},
		"spec with U+0000": {
			edit: func(agent string, b body) body {
				b["spec"] = specNamed(t, agent, func(d map[string]any) { d["instructions"] = "Look\x00 up" })
				return b
			},
			status: http.StatusUnprocessableEntity, code: "invalid_spec", fault: "/instructions",
		},
		"spec that does not conform": {
			edit: func(agent string, b body) body {
				b["spec"] = specNamed(t, agent, func(d map[string]any) { d["extra"] = true })
				return b
			},
			status: http.StatusUnprocessableEntity, code: "invalid_spec", fault: "/extra",
		},
		"name differs from the path": {
			path:   func(agent string) string { return versionsPath(agent + "-other") },
			status: http.StatusUnprocessableEntity, code: "name_mismatch",
		},
		"threat model that does not cover the spec": {
			edit: func(_ string, b body) body {
				b["threat_model"] = json.RawMessage(`{"format":"cursus.threat-model/v1","threats":[]}`)
				return b
			},
			status: http.StatusUnprocessableEntity, code: "invalid_threat_model", fault: "/threats",
		},
		"design record with an empty section": {
			edit: func(_ string, b body) body {
				b["design_record"] = json.RawMessage(`{"format":"cursus.design-record/v1","autonomy":"","run_shape":"a","budgets":"b","allowlists":"c","flow":"d"}`)
				return b
			},
			status: http.StatusUnprocessableEntity, code: "invalid_design_record", fault: "/autonomy",
		},
		"first version with supersedes": {
			edit: func(_ string, b body) body {
				b["supersedes"], b["change_reason"] = "sha256:"+strings.Repeat("0", 64), "spec_change"
				return b
			},
			status: http.StatusUnprocessableEntity, code: "invalid_supersedes",
		},
		"first version with change_reason alone": {
			edit:   func(_ string, b body) body { b["change_reason"] = "spec_change"; return b },
			status: http.StatusUnprocessableEntity, code: "invalid_supersedes",
		},
		"unknown change_reason": {
			edit:   func(_ string, b body) body { b["change_reason"] = "felt_like_it"; return b },
			status: http.StatusBadRequest, code: "invalid_body",
		},
		"unknown body field": {
			edit:   func(_ string, b body) body { b["tenant"] = "other"; return b },
			status: http.StatusBadRequest, code: "invalid_body",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			before := s.count()
			agent := unique("agent")
			b := createBody(t, agent)
			if c.edit != nil {
				b = c.edit(agent, b)
			}
			path := versionsPath(agent)
			if c.path != nil {
				path = c.path(agent)
			}
			tok := c.token
			if tok == "" {
				tok = s.author
			}

			e := wantError(t, s.do(http.MethodPost, path, tok, b), c.status, c.code)
			if c.fault != "" {
				var paths []string
				for _, f := range e.Error.Faults {
					paths = append(paths, f.Path)
				}
				if !strings.Contains(strings.Join(paths, " "), c.fault) {
					t.Errorf("faults %v do not name %s", paths, c.fault)
				}
			}
			s.wantNothingWritten(t, before)
		})
	}
}

func TestCreateRefusesABodyThatIsNotJSONOrTooLarge(t *testing.T) {
	s := newServer(t, nil)
	before := s.count()
	agent := unique("agent")

	wantError(t, s.do(http.MethodPost, versionsPath(agent), s.author, "not json"), http.StatusBadRequest, "invalid_body")
	wantError(t, s.do(http.MethodPost, versionsPath(agent), s.author, `{"spec":{}} {}`), http.StatusBadRequest, "invalid_body")

	large := `{"spec":{"instructions":"` + strings.Repeat("x", MaxBodyBytes) + `"}}`
	wantError(t, s.do(http.MethodPost, versionsPath(agent), s.author, large), http.StatusRequestEntityTooLarge, "invalid_body")

	s.wantNothingWritten(t, before)
}

func TestCreateRefusesABodyOfDeepToolSchemasWithOneFault(t *testing.T) {
	s := newServer(t, nil)
	before := s.count()
	agent := unique("agent")

	const tools, depth = 14, 9000
	deep := json.RawMessage(strings.Repeat(`{"not":`, depth) + "{}" + strings.Repeat("}", depth))
	request := func(instructions string) []byte {
		b := createBody(t, agent)
		b["spec"] = specNamed(t, agent, func(doc map[string]any) {
			set := doc["tools"].(map[string]any)
			lookup := set["lookup_order"].(map[string]any)
			for i := range tools {
				tool := maps.Clone(lookup)
				tool["input_schema"] = deep
				set[fmt.Sprintf("tool_%02d", i)] = tool
			}
			doc["instructions"] = instructions
		})
		data, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	data := request(strings.Repeat("x", MaxBodyBytes-len(request(""))))
	if len(data) != MaxBodyBytes {
		t.Fatalf("the body is %d bytes, want %d", len(data), MaxBodyBytes)
	}

	for _, query := range []string{"", "?dry_run=true"} {
		e := wantError(t, s.do(http.MethodPost, versionsPath(agent)+query, s.author, data), http.StatusUnprocessableEntity, "invalid_spec")
		if len(e.Error.Faults) != 1 || e.Error.Faults[0].Path != "" ||
			!strings.Contains(e.Error.Faults[0].Message, fmt.Sprintf("deeper than %d levels", spec.MaxDepth)) {
			t.Errorf("POST %q: faults = %+v, want the depth fault alone at the root", query, e.Error.Faults)
		}
	}

	s.wantNothingWritten(t, before)
}

func TestAFailedAuditInsertRollsTheCreationBack(t *testing.T) {
	s := newServer(t, failingAppender{})
	before := s.count()
	agent := unique("agent")

	rec := s.do(http.MethodPost, versionsPath(agent), s.author, createBody(t, agent))
	wantError(t, rec, http.StatusInternalServerError, "internal")
	if strings.Contains(rec.Body.String(), "unavailable") {
		t.Errorf("the body shows the internal error: %s", rec.Body.String())
	}
	s.wantNothingWritten(t, before)
}

func TestRepeatedCreationReturnsTheExistingVersionAndWritesNothing(t *testing.T) {
	s := newServer(t, nil)
	agent, first := s.create(t)
	before := s.count()

	b := createBody(t, agent)
	b["threat_model"] = fixture(t, "threat_model_rewritten.json") // same digest, other bytes
	rec := s.do(http.MethodPost, versionsPath(agent), s.author, b)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if again := decode[versionResponse](t, rec); again.Hash != first.Hash || !again.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("repeated creation returned %+v, want the version of %s", again, first.CreatedAt)
	}
	s.wantNothingWritten(t, before)
}

func TestRepeatedCreationThatDiffersIsRefused(t *testing.T) {
	s := newServer(t, nil)
	agent, first := s.create(t)
	// A second version, so that a repeat of it can differ in supersedes.
	secondSpec := specNamed(t, agent, func(d map[string]any) { d["instructions"] = "Look the order up twice." })
	second := body{"spec": secondSpec, "threat_model": fixture(t, "threat_model.json"), "design_record": fixture(t, "design_record.json"),
		"supersedes": first.Hash, "change_reason": "spec_change"}
	if rec := s.do(http.MethodPost, versionsPath(agent), s.author, second); rec.Code != http.StatusCreated {
		t.Fatalf("second version: status = %d, body %s", rec.Code, rec.Body.String())
	}
	before := s.count()

	otherThreatModel := json.RawMessage(strings.Replace(string(fixture(t, "threat_model.json")), "Instructions injected", "Prompts injected", 1))
	otherDesignRecord := json.RawMessage(strings.Replace(string(fixture(t, "design_record.json")), "Twelve steps", "Twelve steps at most", 1))

	cases := map[string]struct {
		edit func(b body)
		hint string
	}{
		"threat model digest":  {func(b body) { b["threat_model"] = otherThreatModel }, "PUT .../threat-model"},
		"design record digest": {func(b body) { b["design_record"] = otherDesignRecord }, "PUT .../design-record"},
		"supersedes":           {func(b body) { b["supersedes"] = "sha256:" + strings.Repeat("1", 64) }, "supersedes differs"},
		"change_reason":        {func(b body) { b["change_reason"] = "model_retired" }, "change_reason differs"},
		"metadata dropped":     {func(b body) { delete(b, "supersedes"); delete(b, "change_reason") }, "supersedes differs"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b := body{}
			for k, v := range second {
				b[k] = v
			}
			c.edit(b)
			e := wantError(t, s.do(http.MethodPost, versionsPath(agent), s.author, b), http.StatusConflict, "conflict")
			if !strings.Contains(e.Error.Message, c.hint) {
				t.Errorf("message %q does not say %q", e.Error.Message, c.hint)
			}
			s.wantNothingWritten(t, before)
		})
	}
}

func TestLaterVersionMetadataIsChecked(t *testing.T) {
	s := newServer(t, nil)
	agent, first := s.create(t)
	_, otherFirst := s.create(t)
	before := s.count()

	later := func(edit func(b body)) body {
		b := body{"spec": specNamed(t, agent, func(d map[string]any) { d["instructions"] = "Changed." }),
			"threat_model": fixture(t, "threat_model.json"), "design_record": fixture(t, "design_record.json"),
			"supersedes": first.Hash, "change_reason": "spec_change"}
		edit(b)
		return b
	}
	cases := map[string]body{
		"missing supersedes":              later(func(b body) { delete(b, "supersedes") }),
		"missing change_reason":           later(func(b body) { delete(b, "change_reason") }),
		"missing both":                    later(func(b body) { delete(b, "supersedes"); delete(b, "change_reason") }),
		"supersedes that does not exist":  later(func(b body) { b["supersedes"] = "sha256:" + strings.Repeat("2", 64) }),
		"supersedes a version of another": later(func(b body) { b["supersedes"] = otherFirst.Hash }),
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			wantError(t, s.do(http.MethodPost, versionsPath(agent), s.author, b), http.StatusUnprocessableEntity, "invalid_supersedes")
			s.wantNothingWritten(t, before)
		})
	}

	rec := s.do(http.MethodPost, versionsPath(agent), s.author, later(func(body) {}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("a later version with both fields: status = %d, body %s", rec.Code, rec.Body.String())
	}
	v := decode[versionResponse](t, rec)
	if v.Supersedes == nil || *v.Supersedes != first.Hash || v.ChangeReason == nil || *v.ChangeReason != "spec_change" {
		t.Errorf("later version = %+v", v)
	}
	if entries := s.auditEntries(t, v.Hash); len(entries) != 1 || entries[0].Refs["supersedes"] != first.Hash {
		t.Errorf("audit entries of the later version = %+v", entries)
	}
}

func TestTheApplicationRoleCannotChangeAVersion(t *testing.T) {
	s := newServer(t, nil)
	agent, v := s.create(t)
	ctx := context.Background()

	statements := map[string]string{
		"update the spec":        `UPDATE control.versions SET spec = '{}' WHERE tenant = $1 AND agent = $2 AND hash = $3`,
		"update the creator":     `UPDATE control.versions SET created_by = 'someone' WHERE tenant = $1 AND agent = $2 AND hash = $3`,
		"delete the version":     `DELETE FROM control.versions WHERE tenant = $1 AND agent = $2 AND hash = $3`,
		"update a document":      `UPDATE control.version_documents SET content = '{}' WHERE tenant = $1 AND agent = $2 AND hash = $3`,
		"delete a document":      `DELETE FROM control.version_documents WHERE tenant = $1 AND agent = $2 AND hash = $3`,
		"update a transition":    `UPDATE control.version_transitions SET to_state = 'active' WHERE tenant = $1 AND agent = $2 AND hash = $3`,
		"delete a transition":    `DELETE FROM control.version_transitions WHERE tenant = $1 AND agent = $2 AND hash = $3`,
		"rename the agent":       `UPDATE control.agents SET name = 'other' WHERE tenant = $1 AND name = $2 AND $3 = $3`,
		"delete the agent":       `DELETE FROM control.agents WHERE tenant = $1 AND name = $2 AND $3 = $3`,
		"truncate versions":      `TRUNCATE control.versions`,
		"truncate the documents": `TRUNCATE control.version_documents`,
	}
	for name, sql := range statements {
		t.Run(name, func(t *testing.T) {
			var args []any
			if strings.Contains(sql, "$1") {
				args = []any{s.tenant, agent, v.Hash}
			}
			_, err := s.app.Exec(ctx, sql, args...)
			var pgErr interface{ SQLState() string }
			if !errors.As(err, &pgErr) || pgErr.SQLState() != "42501" {
				t.Fatalf("%s as the application role returned %v, want SQLSTATE 42501", name, err)
			}
		})
	}
	if rec := s.do(http.MethodGet, versionsPath(agent)+"/"+v.Hash, s.author, nil); rec.Code != http.StatusOK ||
		decode[versionResponse](t, rec).State != lifecycle.StateDraft {
		t.Errorf("the version changed after the refused statements: %s", rec.Body.String())
	}
}

// --- reads ------------------------------------------------------------------

func TestReadEndpointsAnswerAnyAuthenticatedSubjectOfTheTenant(t *testing.T) {
	s := newServer(t, nil)
	agent, v := s.create(t)
	reader := token(s.tenant, "reader-1", "client_service")

	rec := s.do(http.MethodGet, "/v1/agents", reader, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/agents: %d %s", rec.Code, rec.Body.String())
	}
	agents := decode[struct{ Agents []agentResponse }](t, rec).Agents
	if len(agents) != 1 || agents[0].Name != agent || agents[0].CreatedBy != "author-1" {
		t.Errorf("agents = %+v", agents)
	}

	rec = s.do(http.MethodGet, "/v1/agents/"+agent, reader, nil)
	if rec.Code != http.StatusOK || decode[agentResponse](t, rec).Name != agent {
		t.Errorf("GET agent: %d %s", rec.Code, rec.Body.String())
	}

	rec = s.do(http.MethodGet, versionsPath(agent), reader, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET versions: %d %s", rec.Code, rec.Body.String())
	}
	versions := decode[struct{ Versions []versionResponse }](t, rec).Versions
	if len(versions) != 1 || versions[0].Hash != v.Hash || versions[0].Spec != nil {
		t.Errorf("versions = %+v; the list carries no spec", versions)
	}

	rec = s.do(http.MethodGet, versionsPath(agent)+"/"+v.Hash, reader, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET version: %d %s", rec.Code, rec.Body.String())
	}
	if got := decode[versionResponse](t, rec); got.Hash != v.Hash || got.Spec == nil || got.ThreatModel != v.ThreatModel {
		t.Errorf("version = %+v", got)
	}

	rec = s.do(http.MethodGet, "/v1/spec/schema", reader, nil)
	if rec.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(rec.Body.Bytes()), bytes.TrimSpace(spec.SchemaJSON())) {
		t.Errorf("GET /v1/spec/schema: %d", rec.Code)
	}

	for _, path := range []string{"/v1/agents/" + unique("agent"), versionsPath(unique("agent")), versionsPath(agent) + "/sha256:" + strings.Repeat("0", 64)} {
		wantError(t, s.do(http.MethodGet, path, reader, nil), http.StatusNotFound, "not_found")
	}
	wantError(t, s.do(http.MethodGet, "/v1/nothing", reader, nil), http.StatusNotFound, "not_found")
}

func TestOneTenantCannotReadAnothersAgent(t *testing.T) {
	s := newServer(t, nil)
	agent, v := s.create(t)
	stranger := token(unique("tenant"), "author-9", "spec_author", "owner")

	rec := s.do(http.MethodGet, "/v1/agents", stranger, nil)
	if rec.Code != http.StatusOK || len(decode[struct{ Agents []agentResponse }](t, rec).Agents) != 0 {
		t.Errorf("the other tenant lists agents: %s", rec.Body.String())
	}
	for _, path := range []string{"/v1/agents/" + agent, versionsPath(agent), versionsPath(agent) + "/" + v.Hash} {
		wantError(t, s.do(http.MethodGet, path, stranger, nil), http.StatusNotFound, "not_found")
	}
}

func TestTwoTenantsCanEachHoldAnAgentOfTheSameName(t *testing.T) {
	s := newServer(t, nil)
	agent, first := s.create(t)
	other := newServer(t, nil)

	rec := other.do(http.MethodPost, versionsPath(agent), other.author, createBody(t, agent))
	if rec.Code != http.StatusCreated {
		t.Fatalf("second tenant: status = %d, body %s", rec.Code, rec.Body.String())
	}
	second := decode[versionResponse](t, rec)
	if second.Hash != first.Hash {
		t.Errorf("the same spec has hashes %s and %s", first.Hash, second.Hash)
	}
	if c := other.count(); c.agents != 1 || c.versions != 1 {
		t.Errorf("second tenant rows = %+v", c)
	}
}

// --- revision ---------------------------------------------------------------

func revisedThreatModel(t *testing.T) json.RawMessage {
	t.Helper()
	return json.RawMessage(strings.Replace(string(fixture(t, "threat_model.json")),
		"The mail tool takes an order identifier and resolves the recipient itself.",
		"The mail tool takes an order identifier and resolves the recipient itself; the body is checked for addresses.", 1))
}

func TestRevisionStoresTheDocumentAndKeepsTheHashAndState(t *testing.T) {
	s := newServer(t, nil)
	agent, v := s.create(t)
	before := s.count()
	revised := revisedThreatModel(t)

	rec := s.do(http.MethodPut, versionsPath(agent)+"/"+v.Hash+"/threat-model", s.author, revised)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	got := decode[versionResponse](t, rec)
	wantDigest := digestOf(t, revised, kindThreatModel)
	if got.Hash != v.Hash || got.State != lifecycle.StateDraft || got.ThreatModel.Digest != wantDigest || got.ThreatModel.Revision != 2 ||
		got.DesignRecord != v.DesignRecord {
		t.Errorf("after revision = %+v", got)
	}

	var previous *string
	var content json.RawMessage
	err := s.app.QueryRow(context.Background(),
		`SELECT previous_digest, content FROM control.version_documents WHERE tenant = $1 AND agent = $2 AND hash = $3 AND kind = 'threat_model' AND revision = 2`,
		s.tenant, agent, v.Hash).Scan(&previous, &content)
	if err != nil {
		t.Fatal(err)
	}
	if previous == nil || *previous != v.ThreatModel.Digest {
		t.Errorf("previous_digest = %v, want %s", previous, v.ThreatModel.Digest)
	}
	if digestOf(t, content, kindThreatModel) != wantDigest {
		t.Errorf("stored content has digest %s, want %s", digestOf(t, content, kindThreatModel), wantDigest)
	}
	if after := s.count(); after != (counts{before.agents, before.versions, before.documents + 1, before.transitions, before.audit + 1}) {
		t.Errorf("rows after revision %+v, before %+v", after, before)
	}
	entries := s.auditEntries(t, v.Hash)
	if len(entries) != 2 || entries[1].Action != actionThreatModelRevised ||
		entries[1].Digests["threat_model"] != wantDigest || entries[1].Digests["threat_model_previous"] != v.ThreatModel.Digest {
		t.Errorf("audit entries = %+v", entries)
	}

	dr := json.RawMessage(strings.Replace(string(fixture(t, "design_record.json")), "Twelve steps", "Twelve steps at most", 1))
	rec = s.do(http.MethodPut, versionsPath(agent)+"/"+v.Hash+"/design-record", s.author, dr)
	if rec.Code != http.StatusOK {
		t.Fatalf("design record: status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got := decode[versionResponse](t, rec); got.DesignRecord.Revision != 2 || got.DesignRecord.Digest != digestOf(t, dr, kindDesignRecord) || got.Hash != v.Hash {
		t.Errorf("after design record revision = %+v", got)
	}
	if entries := s.auditEntries(t, v.Hash); len(entries) != 3 || entries[2].Action != actionDesignRecordRevised {
		t.Errorf("audit entries = %+v", entries)
	}
}

func TestRevisionWithTheSameDigestWritesNothing(t *testing.T) {
	s := newServer(t, nil)
	agent, v := s.create(t)
	before := s.count()

	rec := s.do(http.MethodPut, versionsPath(agent)+"/"+v.Hash+"/threat-model", s.author, fixture(t, "threat_model_rewritten.json"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got := decode[versionResponse](t, rec); got.ThreatModel != v.ThreatModel {
		t.Errorf("threat model = %+v, want %+v", got.ThreatModel, v.ThreatModel)
	}
	rec = s.do(http.MethodPut, versionsPath(agent)+"/"+v.Hash+"/design-record", s.author, fixture(t, "design_record.json"))
	if rec.Code != http.StatusOK {
		t.Fatalf("design record: status = %d, body %s", rec.Code, rec.Body.String())
	}
	s.wantNothingWritten(t, before)
}

func TestRevisionIsRefusedWithNothingWritten(t *testing.T) {
	s := newServer(t, nil)
	agent, v := s.create(t)
	retiredAgent, retired := s.create(t)
	s.placeState(t, retiredAgent, retired.Hash, lifecycle.StateRetired)
	stranger := token(unique("tenant"), "author-9", "spec_author")
	before := s.count()

	uncovered := json.RawMessage(strings.Replace(string(fixture(t, "threat_model.json")), `"refund_order",`, "", 1))
	path := versionsPath(agent) + "/" + v.Hash + "/threat-model"

	t.Run("no longer covers the spec", func(t *testing.T) {
		e := wantError(t, s.do(http.MethodPut, path, s.author, uncovered), http.StatusUnprocessableEntity, "invalid_threat_model")
		if len(e.Error.Faults) == 0 || !strings.Contains(e.Error.Faults[0].Message, "refund_order") {
			t.Errorf("faults = %+v", e.Error.Faults)
		}
	})
	t.Run("does not conform", func(t *testing.T) {
		wantError(t, s.do(http.MethodPut, path, s.author, json.RawMessage(`{"format":"cursus.threat-model/v2"}`)), http.StatusUnprocessableEntity, "invalid_threat_model")
		wantError(t, s.do(http.MethodPut, versionsPath(agent)+"/"+v.Hash+"/design-record", s.author, json.RawMessage(`{"format":"cursus.design-record/v1"}`)),
			http.StatusUnprocessableEntity, "invalid_design_record")
	})
	t.Run("retired version", func(t *testing.T) {
		wantError(t, s.do(http.MethodPut, versionsPath(retiredAgent)+"/"+retired.Hash+"/threat-model", s.author, revisedThreatModel(t)),
			http.StatusConflict, "version_retired")
	})
	t.Run("another role", func(t *testing.T) {
		wantError(t, s.do(http.MethodPut, path, s.owner, revisedThreatModel(t)), http.StatusForbidden, "forbidden")
	})
	t.Run("another tenant", func(t *testing.T) {
		wantError(t, s.do(http.MethodPut, path, stranger, revisedThreatModel(t)), http.StatusNotFound, "not_found")
	})
	t.Run("unknown version", func(t *testing.T) {
		wantError(t, s.do(http.MethodPut, versionsPath(agent)+"/sha256:"+strings.Repeat("0", 64)+"/threat-model", s.author, revisedThreatModel(t)),
			http.StatusNotFound, "not_found")
	})
	s.wantNothingWritten(t, before)
}

// --- suspension -------------------------------------------------------------

func suspendPath(agent, hash string) string { return versionsPath(agent) + "/" + hash + "/suspend" }

func TestOwnerSuspendsAnActiveVersion(t *testing.T) {
	s := newServer(t, nil)
	agent, v := s.create(t)
	s.placeState(t, agent, v.Hash, lifecycle.StateActive)
	before := s.count()

	rec := s.do(http.MethodPost, suspendPath(agent, v.Hash), s.owner, body{"reason": "red-team evidence expired"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got := decode[versionResponse](t, rec); got.State != lifecycle.StateSuspended || got.Hash != v.Hash {
		t.Errorf("after suspension = %+v", got)
	}

	var from, to, actor, reason string
	err := s.app.QueryRow(context.Background(),
		`SELECT from_state, to_state, actor, reason FROM control.version_transitions WHERE tenant = $1 AND agent = $2 AND hash = $3 ORDER BY seq DESC LIMIT 1`,
		s.tenant, agent, v.Hash).Scan(&from, &to, &actor, &reason)
	if err != nil {
		t.Fatal(err)
	}
	if from != "active" || to != "suspended" || actor != "owner-1" || reason != "red-team evidence expired" {
		t.Errorf("transition = %s -> %s by %s (%s)", from, to, actor, reason)
	}
	if after := s.count(); after != (counts{before.agents, before.versions, before.documents, before.transitions + 1, before.audit + 1}) {
		t.Errorf("rows after suspension %+v, before %+v", after, before)
	}
	if entries := s.auditEntries(t, v.Hash); len(entries) != 2 || entries[1].Action != actionSuspended || entries[1].Actor != "owner-1" {
		t.Errorf("audit entries = %+v", entries)
	}
	if rec := s.do(http.MethodGet, versionsPath(agent)+"/"+v.Hash, s.owner, nil); decode[versionResponse](t, rec).State != lifecycle.StateSuspended {
		t.Errorf("GET after suspension: %s", rec.Body.String())
	}
}

func TestSuspensionIsRefusedWithNothingWritten(t *testing.T) {
	s := newServer(t, nil)
	agent, active := s.create(t)
	s.placeState(t, agent, active.Hash, lifecycle.StateActive)
	draftAgent, draft := s.create(t)
	stranger := token(unique("tenant"), "owner-9", "owner")
	reason := body{"reason": "incident"}
	before := s.count()

	cases := map[string]struct {
		path   string
		token  string
		body   any
		status int
		code   string
	}{
		"without a reason":      {suspendPath(agent, active.Hash), s.owner, body{}, http.StatusBadRequest, "invalid_body"},
		"with a blank reason":   {suspendPath(agent, active.Hash), s.owner, body{"reason": "  "}, http.StatusBadRequest, "invalid_body"},
		"with no body":          {suspendPath(agent, active.Hash), s.owner, nil, http.StatusBadRequest, "invalid_body"},
		"by a spec_author":      {suspendPath(agent, active.Hash), s.author, reason, http.StatusForbidden, "forbidden"},
		"of a draft":            {suspendPath(draftAgent, draft.Hash), s.owner, reason, http.StatusConflict, "invalid_transition"},
		"by another tenant":     {suspendPath(agent, active.Hash), stranger, reason, http.StatusNotFound, "not_found"},
		"of an unknown version": {suspendPath(agent, "sha256:"+strings.Repeat("0", 64)), s.owner, reason, http.StatusNotFound, "not_found"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			wantError(t, s.do(http.MethodPost, c.path, c.token, c.body), c.status, c.code)
		})
	}
	s.wantNothingWritten(t, before)

	// Once suspended, a second suspension is an edge outside the table.
	if rec := s.do(http.MethodPost, suspendPath(agent, active.Hash), s.owner, reason); rec.Code != http.StatusOK {
		t.Fatalf("suspend: %d %s", rec.Code, rec.Body.String())
	}
	wantError(t, s.do(http.MethodPost, suspendPath(agent, active.Hash), s.owner, reason), http.StatusConflict, "invalid_transition")
}

func TestThereIsNoPathThatPromotes(t *testing.T) {
	s := newServer(t, nil)
	agent, v := s.create(t)
	for _, path := range []string{"/promote", "/activate", "/state", ""} {
		rec := s.do(http.MethodPost, versionsPath(agent)+"/"+v.Hash+path, s.owner, body{"state": "active"})
		wantError(t, rec, http.StatusNotFound, "not_found")
	}
	if rec := s.do(http.MethodGet, versionsPath(agent)+"/"+v.Hash, s.owner, nil); decode[versionResponse](t, rec).State != lifecycle.StateDraft {
		t.Errorf("the version left draft: %s", rec.Body.String())
	}
}

func TestTheSecondOfTwoConcurrentSuspensionsIsRefused(t *testing.T) {
	s := newServer(t, nil)
	agent, v := s.create(t)
	s.placeState(t, agent, v.Hash, lifecycle.StateActive)
	before := s.count()

	const writers = 8
	codes := make(chan int, writers)
	start := make(chan struct{})
	for range writers {
		go func() {
			<-start
			codes <- s.do(http.MethodPost, suspendPath(agent, v.Hash), s.owner, body{"reason": "race"}).Code
		}()
	}
	close(start)

	var ok, refused int
	for range writers {
		switch code := <-codes; code {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			refused++
		default:
			t.Errorf("a suspension answered %d", code)
		}
	}
	if ok != 1 || refused != writers-1 {
		t.Errorf("%d suspensions succeeded and %d were refused, want 1 and %d", ok, refused, writers-1)
	}
	if after := s.count(); after.transitions != before.transitions+1 || after.audit != before.audit+1 {
		t.Errorf("rows after the race %+v, before %+v", after, before)
	}
}

func TestConcurrentCreationsOfOneVersionYieldOneRow(t *testing.T) {
	s := newServer(t, nil)
	agent := unique("agent")
	before := s.count()

	const writers = 6
	codes := make(chan int, writers)
	start := make(chan struct{})
	for range writers {
		go func() {
			<-start
			codes <- s.do(http.MethodPost, versionsPath(agent), s.author, createBody(t, agent)).Code
		}()
	}
	close(start)
	var created, repeated, conflicts int
	for range writers {
		switch code := <-codes; code {
		case http.StatusCreated:
			created++
		case http.StatusOK:
			repeated++
		case http.StatusConflict:
			conflicts++
		default:
			t.Errorf("a creation answered %d", code)
		}
	}
	if created != 1 {
		t.Errorf("%d creations answered 201, %d answered 200, %d answered 409", created, repeated, conflicts)
	}
	if after := s.count(); after != (counts{before.agents + 1, before.versions + 1, before.documents + 2, before.transitions + 1, before.audit + 1}) {
		t.Errorf("rows after the race %+v, before %+v", after, before)
	}
}

func TestARepetitionAnswers200WhicheverReadFirstSeesTheCommit(t *testing.T) {
	for _, table := range []string{"control.agents", "control.versions"} {
		t.Run("the creation waits on "+table, func(t *testing.T) {
			rec, hash := overtakenCreation(t, table)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			if v := decode[versionResponse](t, rec); v.Hash != hash || v.State != lifecycle.StateDraft {
				t.Errorf("the repetition returned %+v, want version %s in draft", v, hash)
			}
		})
	}
}

func TestACreationWhoseReadsBothPrecedeTheCommitAnswers409(t *testing.T) {
	rec, _ := overtakenCreation(t, "")
	wantError(t, rec, http.StatusConflict, "conflict")
}

// overtakenCreation answers with a creation that waited while an identical
// one committed: at its read of table when one is named, at its insert of
// the agent otherwise. The other creation is rows with no audit entry.
func overtakenCreation(t *testing.T, table string) (*httptest.ResponseRecorder, string) {
	ctx := context.Background()
	s := newServer(t, nil)

	// The registry gets connections of its own name, so the wait
	// below sees this request and no other test of the database.
	name := unique("waits")
	cfg := s.app.Config().Copy()
	cfg.ConnConfig.RuntimeParams["application_name"] = name
	app, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	New(app, audit.NewStore(time.Now), spec.NewValidator(), time.Now, logger).Routes(mux)
	s.handler = auth.Authenticate(tokenVerifier{}, logger)(mux)

	agent := unique("agent")
	b := createBody(t, agent)
	dry := s.do(http.MethodPost, versionsPath(agent)+"?dry_run=true", s.author, b)
	if dry.Code != http.StatusOK {
		t.Fatalf("dry run: status = %d, body %s", dry.Code, dry.Body.String())
	}
	hash := decode[dryRunResponse](t, dry).Hash
	before := s.count()

	tx, err := s.migrate.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '10s'`); err != nil {
		t.Fatal(err)
	}
	place := func() {
		at := time.Now().UTC()
		for _, insert := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO control.agents (tenant, name, created_at, created_by) VALUES ($1, $2, $3, 'author-1')`,
				[]any{s.tenant, agent, at}},
			{`INSERT INTO control.versions (tenant, agent, hash, spec, created_at, created_by) VALUES ($1, $2, $3, $4, $5, 'author-1')`,
				[]any{s.tenant, agent, hash, []byte(b["spec"].(json.RawMessage)), at}},
			{`INSERT INTO control.version_documents (tenant, agent, hash, kind, revision, digest, content, created_at, created_by)
				  VALUES ($1, $2, $3, 'threat_model', 1, $4, $5, $6, 'author-1')`,
				[]any{s.tenant, agent, hash, digestOf(t, b["threat_model"].(json.RawMessage), kindThreatModel),
					[]byte(b["threat_model"].(json.RawMessage)), at}},
			{`INSERT INTO control.version_documents (tenant, agent, hash, kind, revision, digest, content, created_at, created_by)
				  VALUES ($1, $2, $3, 'design_record', 1, $4, $5, $6, 'author-1')`,
				[]any{s.tenant, agent, hash, digestOf(t, b["design_record"].(json.RawMessage), kindDesignRecord),
					[]byte(b["design_record"].(json.RawMessage)), at}},
			{`INSERT INTO control.version_transitions (tenant, agent, hash, seq, to_state, actor, occurred_at)
				  VALUES ($1, $2, $3, 1, 'draft', 'author-1', $4)`,
				[]any{s.tenant, agent, hash, at}},
		} {
			if _, err := tx.Exec(ctx, insert.sql, insert.args...); err != nil {
				t.Fatalf("place the other creation: %v", err)
			}
		}
	}

	if table == "" {
		place()
	} else if _, err := tx.Exec(ctx, `LOCK TABLE `+table+` IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock %s: %v", table, err)
	}
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer <- s.do(http.MethodPost, versionsPath(agent), s.author, b)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for waiting := 0; waiting == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the creation did not wait")
		}
		time.Sleep(5 * time.Millisecond)
		if err := s.migrate.QueryRow(ctx,
			`SELECT count(*) FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock'`,
			name).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if table != "" {
		place()
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	rec := <-answer
	want := counts{before.agents + 1, before.versions + 1, before.documents + 2, before.transitions + 1, before.audit}
	if after := s.count(); after != want {
		t.Errorf("rows after the answer %+v, want %+v", after, want)
	}
	return rec, hash
}

func TestClaimsAreRequired(t *testing.T) {
	s := newServer(t, nil)
	wantError(t, s.do(http.MethodGet, "/v1/agents", "", nil), http.StatusUnauthorized, "unauthenticated")
	wantError(t, s.do(http.MethodGet, "/v1/agents", "garbage", nil), http.StatusUnauthorized, "unauthenticated")
}
