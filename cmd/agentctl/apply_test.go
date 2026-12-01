package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/config"
	"github.com/AndersonMonteiro/cursus/internal/registry"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

const (
	fixtureDir   = "../../examples/fixture-agent"
	fixtureAgent = "fixture-agent"
	otherKey     = "another-signing-key-for-unit-tests-only"
)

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

func unique(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

// api is the handler stack of cmd/api over the test database. Nothing in the
// control schema can be deleted, so every test works in a tenant of its own.
type api struct {
	t        *testing.T
	url      string
	db       *pgxpool.Pool
	tenant   string
	requests atomic.Int64
}

func newAPI(t *testing.T) *api {
	t.Helper()
	a := &api{t: t, db: pool(t, config.EnvDatabaseURL), tenant: unique("tenant")}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	verifier, err := auth.NewHS256Verifier([]byte(testKey), time.Now)
	if err != nil {
		t.Fatalf("NewHS256Verifier: %v", err)
	}
	mux := http.NewServeMux()
	registry.New(a.db, audit.NewStore(time.Now), spec.NewValidator(), time.Now, logger).Routes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		apierror.Write(w, http.StatusNotFound, apierror.CodeNotFound, "no such path")
	})
	authenticated := auth.Authenticate(verifier, logger)(mux)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.requests.Add(1)
		authenticated.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	a.url = srv.URL
	return a
}

func mint(t *testing.T, key, tenant string, roles ...auth.Role) string {
	t.Helper()
	issuer, err := auth.NewIssuer([]byte(key), time.Now)
	if err != nil {
		t.Fatalf("NewIssuer: %v", err)
	}
	signed, err := issuer.Issue("author-1", tenant, roles, time.Minute)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	return signed
}

func (a *api) author() string {
	return mint(a.t, testKey, a.tenant, auth.RoleSpecAuthor)
}

func (a *api) versions(agent string) int {
	a.t.Helper()
	var n int
	err := a.db.QueryRow(context.Background(),
		`SELECT (SELECT count(*) FROM control.agents WHERE tenant = $1 AND name = $2)
		      + (SELECT count(*) FROM control.versions WHERE tenant = $1 AND agent = $2)
		      + (SELECT count(*) FROM control.version_documents WHERE tenant = $1 AND agent = $2)
		      + (SELECT count(*) FROM control.version_transitions WHERE tenant = $1 AND agent = $2)
		      + (SELECT count(*) FROM audit.entries WHERE tenant = $1 AND refs->>'agent' = $2)`,
		a.tenant, agent).Scan(&n)
	if err != nil {
		a.t.Fatalf("count rows: %v", err)
	}
	return n
}

func vars(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func clientEnv(url, token string) func(string) string {
	return vars(map[string]string{envAPIURL: url, envToken: token})
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixtureDir, name))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	return string(data)
}

func write(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func specWith(t *testing.T, old, replacement string) string {
	t.Helper()
	original := fixture(t, "agent.yaml")
	if !strings.Contains(original, old) {
		t.Fatalf("the fixture spec does not hold %q", old)
	}
	return write(t, "agent.yaml", strings.Replace(original, old, replacement, 1))
}

func withDocuments(args ...string) []string {
	return append(args,
		"--threat-model", filepath.Join(fixtureDir, "threat-model.yaml"),
		"--design-record", filepath.Join(fixtureDir, "design-record.yaml"))
}

func wantNoToken(t *testing.T, token string, stdout, stderr *bytes.Buffer) {
	t.Helper()
	if strings.Contains(stdout.String(), token) || strings.Contains(stderr.String(), token) {
		t.Errorf("the token was printed: stdout %q, stderr %q", stdout.String(), stderr.String())
	}
}

func fixtureHash(t *testing.T) string {
	t.Helper()
	converted, err := yamlToJSON([]byte(fixture(t, "agent.yaml")))
	if err != nil {
		t.Fatalf("yamlToJSON: %v", err)
	}
	s, err := spec.Decode(converted)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	hash, err := s.Hash()
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	return hash
}

func TestValidatePrintsTheHashTheLegsAndWhetherTheDocumentsWereChecked(t *testing.T) {
	a := newAPI(t)
	spec := filepath.Join(fixtureDir, "agent.yaml")
	cases := map[string]struct {
		args    []string
		checked string
	}{
		"the spec alone":     {[]string{"validate", "-f", spec}, "documents checked: no\n"},
		"with the documents": {withDocuments("validate", "-f", spec), "documents checked: yes\n"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			if code := run(tc.args, clientEnv(a.url, a.author()), &stdout, &stderr); code != 0 {
				t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
			}

			want := "hash: " + fixtureHash(t) + "\n" +
				"leg private_data: tools lookup_order\n" +
				"leg untrusted_input: inputs run_input; tools fetch_page\n" +
				"leg outbound: tools send_email\n" +
				tc.checked
			if stdout.String() != want {
				t.Errorf("stdout:\n%s\nwant:\n%s", stdout.String(), want)
			}
		})
	}
	if n := a.versions(fixtureAgent); n != 0 {
		t.Errorf("a dry run wrote %d rows", n)
	}
}

func TestApplyCreatesTheVersionInDraft(t *testing.T) {
	a := newAPI(t)
	agent := unique("agent")
	args := withDocuments("apply", "-f", specWith(t, "name: "+fixtureAgent, "name: "+agent))
	var stdout, stderr bytes.Buffer

	if code := run(args, clientEnv(a.url, a.author()), &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}

	var hash, state string
	err := a.db.QueryRow(context.Background(),
		`SELECT v.hash, t.to_state FROM control.versions v
		   JOIN control.version_transitions t USING (tenant, agent, hash)
		  WHERE v.tenant = $1 AND v.agent = $2`, a.tenant, agent).Scan(&hash, &state)
	if err != nil {
		t.Fatalf("read the version: %v", err)
	}
	if want := "hash: " + hash + "\nstate: draft\n"; stdout.String() != want || state != "draft" {
		t.Errorf("stdout = %q, want %q; stored state %q", stdout.String(), want, state)
	}
	// agent, version, two documents, one transition, one audit entry
	if n := a.versions(agent); n != 6 {
		t.Errorf("the creation wrote %d rows, want 6", n)
	}

	var again bytes.Buffer
	if code := run(args, clientEnv(a.url, a.author()), &again, &stderr); code != 0 {
		t.Fatalf("second apply: exit code = %d, stderr = %q", code, stderr.String())
	}
	if again.String() != stdout.String() {
		t.Errorf("second apply printed %q, want %q", again.String(), stdout.String())
	}
	if n := a.versions(agent); n != 6 {
		t.Errorf("after the second apply there are %d rows, want 6", n)
	}
}

func TestARequestTheAPIRefusesExitsNonZeroWithNothingWritten(t *testing.T) {
	a := newAPI(t)
	threatModel := filepath.Join(fixtureDir, "threat-model.yaml")
	designRecord := filepath.Join(fixtureDir, "design-record.yaml")
	uncovered := write(t, "threat-model.yaml", strings.Replace(fixture(t, "threat-model.yaml"), "refund_order, ", "", 1))
	cases := map[string]struct {
		args  func(specFile string) []string
		old   string
		new   string
		token func() string
		want  []string
	}{
		"a spec refused by validation": {
			args: func(f string) []string { return withDocuments("apply", "-f", f) },
			old:  "risk_tier: high", new: "risk_tier: medium",
			want: []string{"422 invalid_spec", "  /risk_tier: declares medium"},
		},
		"the same spec in a dry run": {
			args: func(f string) []string { return []string{"validate", "-f", f} },
			old:  "risk_tier: high", new: "risk_tier: medium",
			want: []string{"422 invalid_spec", "  /risk_tier: declares medium"},
		},
		"a value an older YAML reading would turn into a boolean": {
			args: func(f string) []string { return withDocuments("apply", "-f", f) },
			old:  "private_data: true", new: "private_data: no",
			want: []string{"422 invalid_spec", "  /tools/lookup_order/private_data: "},
		},
		"no threat model": {
			args: func(f string) []string { return []string{"apply", "-f", f, "--design-record", designRecord} },
			want: []string{"400 invalid_body: threat_model is required"},
		},
		"no design record": {
			args: func(f string) []string { return []string{"apply", "-f", f, "--threat-model", threatModel} },
			want: []string{"400 invalid_body: design_record is required"},
		},
		"a threat model that does not cover the spec": {
			args: func(f string) []string {
				return []string{"apply", "-f", f, "--threat-model", uncovered, "--design-record", designRecord}
			},
			want: []string{"422 invalid_threat_model", "  /threats: ", "refund_order"},
		},
		"a token signed with another key": {
			args:  func(f string) []string { return withDocuments("apply", "-f", f) },
			token: func() string { return mint(t, otherKey, a.tenant, auth.RoleSpecAuthor) },
			want:  []string{"401 unauthenticated"},
		},
		"a token that is not one": {
			args:  func(f string) []string { return withDocuments("validate", "-f", f) },
			token: func() string { return "not-a-token-0123456789" },
			want:  []string{"401 unauthenticated"},
		},
		"a token without the role": {
			args:  func(f string) []string { return withDocuments("apply", "-f", f) },
			token: func() string { return mint(t, testKey, a.tenant, auth.RoleOwner) },
			want:  []string{"403 forbidden"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			agent := unique("agent")
			content := strings.Replace(fixture(t, "agent.yaml"), "name: "+fixtureAgent, "name: "+agent, 1)
			if tc.old != "" {
				if !strings.Contains(content, tc.old) {
					t.Fatalf("the fixture spec does not hold %q", tc.old)
				}
				content = strings.Replace(content, tc.old, tc.new, 1)
			}
			token := a.author()
			if tc.token != nil {
				token = tc.token()
			}
			var stdout, stderr bytes.Buffer

			code := run(tc.args(write(t, "agent.yaml", content)), clientEnv(a.url, token), &stdout, &stderr)

			if code != exitFailure {
				t.Errorf("exit code = %d, want %d", code, exitFailure)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr %q does not hold %q", stderr.String(), want)
				}
			}
			wantNoToken(t, token, &stdout, &stderr)
			if n := a.versions(agent); n != 0 {
				t.Errorf("the refused request wrote %d rows", n)
			}
		})
	}
}

// counting answers every request with a 500 and counts them, for the cases
// in which the command must stop before sending anything.
func counting(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &requests
}

func TestAFileThatCannotBeConvertedIsNotSent(t *testing.T) {
	const token = "token-value-that-must-not-be-printed"
	url, requests := counting(t)
	valid := filepath.Join(fixtureDir, "agent.yaml")
	missing := filepath.Join(t.TempDir(), "absent.yaml")
	duplicate := write(t, "duplicate.yaml", fixture(t, "agent.yaml")+"risk_tier: low\n")
	nameless := write(t, "nameless.yaml", strings.Replace(fixture(t, "agent.yaml"), "name: "+fixtureAgent+"\n", "", 1))
	cases := map[string]struct {
		args []string
		want string
	}{
		"a missing spec file":                    {[]string{"apply", "-f", missing}, "absent.yaml"},
		"a missing threat model file":            {[]string{"apply", "-f", valid, "--threat-model", missing, "--design-record", filepath.Join(fixtureDir, "design-record.yaml")}, "absent.yaml"},
		"a missing design record file":           {[]string{"validate", "-f", valid, "--threat-model", filepath.Join(fixtureDir, "threat-model.yaml"), "--design-record", missing}, "absent.yaml"},
		"a spec with a duplicate key":            {[]string{"apply", "-f", duplicate}, `mapping key "risk_tier" already defined`},
		"a duplicate key in a dry run":           {[]string{"validate", "-f", duplicate}, `mapping key "risk_tier" already defined`},
		"a threat model with a duplicate key":    {[]string{"apply", "-f", valid, "--threat-model", duplicate}, `mapping key "risk_tier" already defined`},
		"a spec without the name the path needs": {[]string{"apply", "-f", nameless}, "states no name"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := run(tc.args, clientEnv(url, token), &stdout, &stderr)

			if code != exitFailure {
				t.Errorf("exit code = %d, want %d", code, exitFailure)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing", stdout.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr %q does not hold %q", stderr.String(), tc.want)
			}
			wantNoToken(t, token, &stdout, &stderr)
		})
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d requests were sent, want none", n)
	}
}

func TestAnUnreachableAPIExitsNonZeroWithoutTheToken(t *testing.T) {
	const token = "token-value-that-must-not-be-printed"
	url, _ := counting(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	cases := map[string]struct {
		url  string
		want string
	}{
		"nothing listens at the address": {closed.URL, "cannot reach the API"},
		"the answer is not the API's":    {url, "the API answered 500 Internal Server Error"},
	}
	for name, tc := range cases {
		for _, command := range []string{"validate", "apply"} {
			t.Run(name+"/"+command, func(t *testing.T) {
				var stdout, stderr bytes.Buffer

				code := run(withDocuments(command, "-f", filepath.Join(fixtureDir, "agent.yaml")), clientEnv(tc.url, token), &stdout, &stderr)

				if code != exitFailure {
					t.Errorf("exit code = %d, want %d", code, exitFailure)
				}
				if stdout.Len() != 0 {
					t.Errorf("stdout = %q, want nothing", stdout.String())
				}
				if !strings.Contains(stderr.String(), tc.want) {
					t.Errorf("stderr %q does not hold %q", stderr.String(), tc.want)
				}
				wantNoToken(t, token, &stdout, &stderr)
			})
		}
	}
}

func TestARedirectIsNotFollowedWithTheToken(t *testing.T) {
	const token = "token-value-that-must-not-be-printed"
	var elsewhere atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	t.Cleanup(target.Close)
	redirecting := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	t.Cleanup(redirecting.Close)
	var stdout, stderr bytes.Buffer

	code := run([]string{"validate", "-f", filepath.Join(fixtureDir, "agent.yaml")}, clientEnv(redirecting.URL, token), &stdout, &stderr)

	if code != exitFailure || !strings.Contains(stderr.String(), "the API answered 307") {
		t.Errorf("exit code = %d, stderr = %q", code, stderr.String())
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the request followed the redirect %d times", n)
	}
}

func TestValidateAndApplyRefuseIncompleteInput(t *testing.T) {
	const token = "token-value-that-must-not-be-printed"
	url, requests := counting(t)
	spec := filepath.Join(fixtureDir, "agent.yaml")
	cases := map[string]struct {
		args []string
		env  map[string]string
		want string
	}{
		"no spec file":       {[]string{"apply"}, map[string]string{envAPIURL: url, envToken: token}, "-f is required"},
		"a stray argument":   {[]string{"validate", "-f", spec, "extra"}, map[string]string{envAPIURL: url, envToken: token}, "extra"},
		"an unknown flag":    {[]string{"apply", "-f", spec, "--supersedes", "x"}, map[string]string{envAPIURL: url, envToken: token}, "supersedes"},
		"no API address":     {[]string{"apply", "-f", spec}, map[string]string{envToken: token}, envAPIURL + " is not set"},
		"no token":           {[]string{"validate", "-f", spec}, map[string]string{envAPIURL: url}, envToken + " is not set"},
		"an address of file": {[]string{"apply", "-f", spec}, map[string]string{envAPIURL: "file:///tmp/api", envToken: token}, "not an http or https URL"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := run(tc.args, vars(tc.env), &stdout, &stderr)

			if code != exitUsage {
				t.Errorf("exit code = %d, want %d", code, exitUsage)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr %q does not hold %q", stderr.String(), tc.want)
			}
			wantNoToken(t, token, &stdout, &stderr)
		})
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d requests were sent, want none", n)
	}
}
