package model

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type stubProvider struct{}

func (stubProvider) Call(context.Context, Request) (Response, error) { return Response{}, nil }

func TestAProviderIsFoundByTheNameItWasRegisteredUnder(t *testing.T) {
	r := NewRegistry()
	if err := r.Register("example", stubProvider{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, ok := r.Provider("example"); !ok {
		t.Errorf("Provider(example) not found")
	}
}

func TestAProviderNameWithoutARegistrationIsNotFound(t *testing.T) {
	r := NewRegistry()
	if err := r.Register("example", stubProvider{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	for _, name := range []string{"", "other", "Example", "example "} {
		if p, ok := r.Provider(name); ok || p != nil {
			t.Errorf("Provider(%q) = %v, %v; want none", name, p, ok)
		}
	}
}

func TestARegistrationIsRefused(t *testing.T) {
	r := NewRegistry()
	if err := r.Register("example", stubProvider{}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	cases := map[string]struct {
		name     string
		provider Provider
	}{
		"a second provider under one name": {"example", stubProvider{}},
		"an empty name":                    {"", stubProvider{}},
		"no provider":                      {"other", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := r.Register(tc.name, tc.provider); err == nil {
				t.Errorf("Register(%q) accepted", tc.name)
			}
		})
	}
}

func TestOnlyAProviderErrorMarkedRetryableIsRetryable(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"retryable":         {&Error{Retryable: true, Err: errors.New("overloaded")}, true},
		"wrapped retryable": {fmt.Errorf("call: %w", &Error{Retryable: true, Err: errors.New("overloaded")}), true},
		"not retryable":     {&Error{Err: errors.New("invalid request")}, false},
		"another error":     {errors.New("connection reset"), false},
		"no error":          {nil, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := IsRetryable(tc.err); got != tc.want {
				t.Errorf("IsRetryable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestToolCallsAreReturnedInTheOrderOfTheResponse(t *testing.T) {
	r := Response{Blocks: []Block{
		{Kind: BlockOpaque, Opaque: []byte(`{"type":"thinking"}`)},
		{Kind: BlockToolCall, ToolCall: &ToolCall{ID: "call-1", Name: "lookup_order"}},
		{Kind: BlockText, Text: "one more"},
		{Kind: BlockToolCall, ToolCall: &ToolCall{ID: "call-2", Name: "fetch_page"}},
	}}
	calls := r.ToolCalls()
	if len(calls) != 2 || calls[0].ID != "call-1" || calls[1].ID != "call-2" {
		t.Errorf("ToolCalls = %+v, want call-1 then call-2", calls)
	}
}

func TestOnlyTheFiveStopReasonsAreKnown(t *testing.T) {
	for _, s := range []StopReason{StopEndTurn, StopToolUse, StopMaxTokens, StopRefusal, StopContextWindowExceeded} {
		if !s.Known() {
			t.Errorf("%q is not known", s)
		}
	}
	for _, s := range []StopReason{"", "pause_turn", "stop_sequence", "END_TURN"} {
		if s.Known() {
			t.Errorf("%q is known", s)
		}
	}
}
