// Package model holds the interface the loop calls a model through and the
// registry of providers by the name a spec states (ADR-0010).
package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

type Provider interface {
	Call(ctx context.Context, r Request) (Response, error)
}

// Request is one call. Parameters is the object of the spec as written: the
// provider checks it.
type Request struct {
	Model        string          `json:"model"`
	Parameters   json.RawMessage `json:"parameters,omitempty"`
	Instructions string          `json:"instructions,omitempty"`
	Messages     []Message       `json:"messages"`
	Tools        []Tool          `json:"tools,omitempty"`
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

type Message struct {
	Role   Role    `json:"role"`
	Blocks []Block `json:"blocks"`
}

type BlockKind string

const (
	BlockText       BlockKind = "text"
	BlockToolCall   BlockKind = "tool_call"
	BlockToolResult BlockKind = "tool_result"
	// BlockOpaque is a block of the provider the caller cannot read. It goes
	// back in the next request unchanged and in its place.
	BlockOpaque BlockKind = "opaque"
)

// Block holds the field of its kind and no other.
type Block struct {
	Kind       BlockKind       `json:"kind"`
	Text       string          `json:"text,omitempty"`
	ToolCall   *ToolCall       `json:"tool_call,omitempty"`
	ToolResult *ToolResult     `json:"tool_result,omitempty"`
	Opaque     json.RawMessage `json:"opaque,omitempty"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type ToolResult struct {
	CallID  string `json:"call_id"`
	Content string `json:"content"`
	IsError bool   `json:"is_error,omitempty"`
}

type StopReason string

const (
	StopEndTurn               StopReason = "end_turn"
	StopToolUse               StopReason = "tool_use"
	StopMaxTokens             StopReason = "max_tokens"
	StopRefusal               StopReason = "refusal"
	StopContextWindowExceeded StopReason = "context_window_exceeded"
)

func (s StopReason) Known() bool {
	switch s {
	case StopEndTurn, StopToolUse, StopMaxTokens, StopRefusal, StopContextWindowExceeded:
		return true
	}
	return false
}

type Response struct {
	Blocks     []Block    `json:"blocks"`
	StopReason StopReason `json:"stop_reason"`
	Usage      Usage      `json:"usage"`
	Cost       Cost       `json:"cost"`
	RequestID  string     `json:"request_id"`
}

// ToolCalls returns the calls of the response in the order the model wrote
// them.
func (r Response) ToolCalls() []ToolCall {
	var calls []ToolCall
	for _, b := range r.Blocks {
		if b.Kind == BlockToolCall && b.ToolCall != nil {
			calls = append(calls, *b.ToolCall)
		}
	}
	return calls
}

// Usage holds the four counts of a call. The input of the call is the sum of
// InputTokens, CacheCreationTokens, and CacheReadTokens.
type Usage struct {
	InputTokens         int64 `json:"input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_tokens"`
	CacheReadTokens     int64 `json:"cache_read_tokens"`
}

// MicrosPerMinorUnit is how many units of Cost.Micros make one minor unit of
// the currency, the unit budgets.max_cost.amount is written in.
const MicrosPerMinorUnit = 1_000_000

// Cost is what the provider charges for one call, in millionths of the minor
// unit of the currency: one call costs far less than one minor unit.
type Cost struct {
	Micros   int64  `json:"micros"`
	Currency string `json:"currency"`
}

// Error is the error of a provider. A caller retries a call only when
// Retryable is set.
type Error struct {
	Retryable bool
	Err       error
}

func (e *Error) Error() string { return e.Err.Error() }

func (e *Error) Unwrap() error { return e.Err }

// IsRetryable reports whether a provider classed the error as one a later
// attempt may not meet. An error that is not of a provider is not.
func IsRetryable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Retryable
}

type Registry struct {
	providers map[string]Provider
}

func NewRegistry() *Registry {
	return &Registry{providers: map[string]Provider{}}
}

// Register is called while a process starts, before any call. The name is
// the one a spec states in model.provider.
func (r *Registry) Register(name string, p Provider) error {
	if name == "" || p == nil {
		return errors.New("model: a registration names a provider and holds one")
	}
	if _, taken := r.providers[name]; taken {
		return fmt.Errorf("model: provider %q is already registered", name)
	}
	r.providers[name] = p
	return nil
}

func (r *Registry) Provider(name string) (Provider, bool) {
	p, ok := r.providers[name]
	return p, ok
}
