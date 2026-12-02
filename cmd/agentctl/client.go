package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	envAPIURL = "CURSUS_API_URL"
	envToken  = "CURSUS_TOKEN" // #nosec G101 -- name of the variable, not a credential

	requestTimeout   = 30 * time.Second
	maxResponseBytes = 1 << 20
)

const (
	exitFailure = 1
	exitUsage   = 2
)

func say(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

type client struct {
	base  string
	token string
	http  *http.Client
}

// The token is read from the environment and never from a flag, which would
// leave it in the shell history and the process list.
func newClient(getenv func(string) string) (*client, error) {
	raw := getenv(envAPIURL)
	if raw == "" {
		return nil, errors.New(envAPIURL + " is not set")
	}
	base, err := url.Parse(raw)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, errors.New(envAPIURL + " is not an http or https URL")
	}
	token := getenv(envToken)
	if token == "" {
		return nil, errors.New(envToken + " is not set")
	}
	return &client{
		base:  strings.TrimRight(raw, "/"),
		token: token,
		http: &http.Client{
			Timeout: requestTimeout,
			// A redirect is shown as the answer it is, so the token is sent
			// only to the address the operator named.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *client) post(ctx context.Context, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, errors.New("the request could not be built from " + envAPIURL)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		// A url.Error repeats the address, which may carry credentials.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return 0, nil, fmt.Errorf("cannot reach the API: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // nothing to do with a failed close of a read body
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, fmt.Errorf("cannot read the answer of the API: %w", err)
	}
	return resp.StatusCode, answer, nil
}

type errorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Faults  []struct {
			Path    string `json:"path"`
			Message string `json:"message"`
		} `json:"faults"`
	} `json:"error"`
}

func refusal(w io.Writer, command string, status int, answer []byte) {
	var env errorEnvelope
	if err := json.Unmarshal(answer, &env); err != nil || env.Error.Code == "" {
		say(w, "agentctl %s: the API answered %d %s\n", command, status, http.StatusText(status))
		return
	}
	say(w, "agentctl %s: the API answered %d %s: %s\n", command, status, env.Error.Code, env.Error.Message)
	for _, f := range env.Error.Faults {
		path := f.Path
		if path == "" {
			path = "(root)"
		}
		say(w, "  %s: %s\n", path, f.Message)
	}
}
