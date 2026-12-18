package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/binding"
	"github.com/AndersonMonteiro/cursus/internal/health"
	"github.com/AndersonMonteiro/cursus/internal/registry"
	runs "github.com/AndersonMonteiro/cursus/internal/run"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// staticVerifier accepts one token without a role and, when author is set,
// a second one that holds spec_author.
type staticVerifier struct{ accepted, author string }

func (s staticVerifier) Verify(_ context.Context, token string) (auth.Claims, error) {
	switch {
	case token == s.accepted:
		return auth.Claims{Subject: "dev-user", Tenant: "demo"}, nil
	case s.author != "" && token == s.author:
		return auth.Claims{Subject: "author-1", Tenant: "demo", Roles: []auth.Role{auth.RoleSpecAuthor}}, nil
	}
	return auth.Claims{}, errors.New("not an accepted token")
}

func testRoutes() http.Handler {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// No database: only routes that read none are exercised here.
	reg := registry.New(nil, nil, spec.NewValidator(), time.Now, logger)
	return routes(logger, staticVerifier{accepted: "good", author: "author"}, health.Readiness(logger, time.Second), reg,
		binding.New(nil, nil, time.Now, logger),
		runs.NewAPI(runs.New(nil, nil, time.Now, logger), nil, runs.DefaultStartTimeout))
}

func get(handler http.Handler, method, path, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestHealthEndpointsNeedNoToken(t *testing.T) {
	handler := testRoutes()
	for _, path := range []string{"/healthz", "/readyz"} {
		if recorder := get(handler, http.MethodGet, path, ""); recorder.Code != http.StatusOK {
			t.Errorf("GET %s without a token: status = %d, want 200", path, recorder.Code)
		}
	}
}

func TestEveryOtherPathNeedsAToken(t *testing.T) {
	handler := testRoutes()
	requests := []struct{ method, path string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/anything"},
		{http.MethodGet, "/healthz/extra"},
		{http.MethodPost, "/healthz"},
	}
	for _, request := range requests {
		for _, token := range []string{"", "bad"} {
			recorder := get(handler, request.method, request.path, token)

			if recorder.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with token %q: status = %d, want 401", request.method, request.path, token, recorder.Code)
			}
			if !strings.Contains(recorder.Body.String(), `"code":"unauthenticated"`) {
				t.Errorf("%s %s: body %q is not the error envelope", request.method, request.path, recorder.Body.String())
			}
		}
	}
}

func TestAValidTokenPassesAuthentication(t *testing.T) {
	recorder := get(testRoutes(), http.MethodGet, "/anything", "good")

	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), `"code":"not_found"`) {
		t.Errorf("body %q is not the JSON 404 envelope", recorder.Body.String())
	}
}

func TestTheSchemaIsServedBehindAuthentication(t *testing.T) {
	handler := testRoutes()
	if recorder := get(handler, http.MethodGet, "/v1/spec/schema", ""); recorder.Code != http.StatusUnauthorized {
		t.Errorf("without a token: status = %d, want 401", recorder.Code)
	}
	recorder := get(handler, http.MethodGet, "/v1/spec/schema", "good")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), `"cursus.agent/v1"`) {
		t.Errorf("body does not hold the schema of cursus.agent/v1")
	}
}

// serve starts the server of cmd/api on a free local port with the given
// timeouts and returns its address.
func serve(t *testing.T, limits timeouts) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := newServer(listener.Addr().String(), testRoutes(), limits)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return listener.Addr().String()
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// closedAfter reads rest, which is conn or a reader over it, until the
// server closes the connection, and returns how long that took and what was
// read. A connection still open at patience fails the test.
func closedAfter(t *testing.T, conn net.Conn, rest io.Reader, patience time.Duration) (time.Duration, string) {
	t.Helper()
	start := time.Now()
	if err := conn.SetReadDeadline(start.Add(patience)); err != nil {
		t.Fatal(err)
	}
	sent, err := io.ReadAll(rest)
	if err != nil {
		t.Fatalf("the server had not closed the connection after %s: %v", patience, err)
	}
	return time.Since(start), string(sent)
}

const (
	shortTimeout = 300 * time.Millisecond
	patience     = 3 * time.Second
)

func TestARequestWhoseBodyStallsIsClosedWithinTheReadTimeout(t *testing.T) {
	addr := serve(t, timeouts{readHeader: time.Minute, read: shortTimeout, write: time.Minute, idle: time.Minute})
	conn := dial(t, addr)

	request := "POST /v1/agents/order-helper/versions?dry_run=true HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Authorization: Bearer author\r\n" +
		"Content-Type: application/json\r\n" +
		"Content-Length: 1000\r\n\r\n" +
		`{"spec":`
	if _, err := conn.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}

	took, sent := closedAfter(t, conn, conn, patience)
	if took < shortTimeout/2 {
		t.Errorf("closed after %s, before the read timeout of %s could have passed", took, shortTimeout)
	}
	status, _, _ := strings.Cut(sent, "\r\n")
	t.Logf("closed after %s with a read timeout of %s, having answered %q", took, shortTimeout, status)
}

func TestAnIdleKeepAliveConnectionIsClosedWithinTheIdleTimeout(t *testing.T) {
	addr := serve(t, timeouts{readHeader: time.Minute, read: time.Minute, write: time.Minute, idle: shortTimeout})
	conn := dial(t, addr)

	if _, err := conn.Write([]byte("GET /healthz HTTP/1.1\r\nHost: " + addr + "\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || response.Close {
		t.Fatalf("first request: status = %d, close = %t, want 200 on a connection kept alive", response.StatusCode, response.Close)
	}

	took, _ := closedAfter(t, conn, reader, patience)
	if took < shortTimeout/2 {
		t.Errorf("closed after %s, before the idle timeout of %s could have passed", took, shortTimeout)
	}
	t.Logf("closed after %s with an idle timeout of %s", took, shortTimeout)
}

func TestACompleteRequestIsAnsweredUnderShortTimeouts(t *testing.T) {
	addr := serve(t, timeouts{readHeader: shortTimeout, read: shortTimeout, write: shortTimeout, idle: shortTimeout})
	client := &http.Client{Timeout: patience}
	spec, err := os.ReadFile("../../internal/spec/testdata/valid.json")
	if err != nil {
		t.Fatal(err)
	}

	requests := []struct {
		method, path, token, body string
		status                    int
		contains                  string
	}{
		{http.MethodGet, "/healthz", "", "", http.StatusOK, ""},
		{http.MethodGet, "/v1/spec/schema", "good", "", http.StatusOK, `"cursus.agent/v1"`},
		{http.MethodGet, "/anything", "good", "", http.StatusNotFound, `"code":"not_found"`},
		{http.MethodPost, "/v1/agents/order-helper/versions?dry_run=true", "good", `{"spec":{}}`, http.StatusForbidden, `"code":"forbidden"`},
		{http.MethodPost, "/v1/agents/order-helper/versions?dry_run=true", "author", `{"spec":` + string(spec) + `}`, http.StatusOK, `"hash":"sha256:`},
	}
	for _, r := range requests {
		request, err := http.NewRequest(r.method, "http://"+addr+r.path, strings.NewReader(r.body))
		if err != nil {
			t.Fatal(err)
		}
		if r.token != "" {
			request.Header.Set("Authorization", "Bearer "+r.token)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", r.method, r.path, err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatalf("%s %s: read the answer: %v", r.method, r.path, err)
		}
		if response.StatusCode != r.status || !strings.Contains(string(body), r.contains) {
			t.Errorf("%s %s: status = %d, body %q; want %d holding %q", r.method, r.path, response.StatusCode, body, r.status, r.contains)
		}
	}
}
