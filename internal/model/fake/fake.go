// Package fake is a model provider that answers from a script, for tests and
// for the local stack (ADR-0010).
package fake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/AndersonMonteiro/cursus/internal/model"
)

const Format = "cursus.fake-model/v1"

type Script struct {
	Format string `json:"format"`
	Turns  []Turn `json:"turns"`
}

// Turn is the answer to the request that holds as many assistant messages as
// turns came before it.
type Turn struct {
	Blocks     []model.Block    `json:"blocks,omitempty"`
	StopReason model.StopReason `json:"stop_reason,omitempty"`
	Usage      model.Usage      `json:"usage"`
	Cost       model.Cost       `json:"cost"`
	RequestID  string           `json:"request_id,omitempty"`
	Error      *TurnError       `json:"error,omitempty"`
}

// TurnError makes the turn fail. With Times above zero the turn fails that
// many requests and then answers; with zero it fails every request.
type TurnError struct {
	Retryable bool `json:"retryable"`
	Times     int  `json:"times,omitempty"`
}

// Load reads the script a file holds.
func Load(path string) (Script, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the path is configuration of the process
	if err != nil {
		return Script{}, fmt.Errorf("fake: read the script: %w", err)
	}
	return Decode(data)
}

func Decode(data []byte) (Script, error) {
	var s Script
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Script{}, fmt.Errorf("fake: the script does not decode: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Script{}, errors.New("fake: the script holds more than one JSON value")
	}
	if s.Format != Format {
		return Script{}, fmt.Errorf("fake: the script states the format %q, want %q", s.Format, Format)
	}
	if len(s.Turns) == 0 {
		return Script{}, errors.New("fake: the script holds no turn")
	}
	for i, turn := range s.Turns {
		if err := turn.check(); err != nil {
			return Script{}, fmt.Errorf("fake: turn %d: %w", i, err)
		}
	}
	return s, nil
}

func (t Turn) check() error {
	if t.Error != nil && t.Error.Times < 0 {
		return errors.New("error.times is negative")
	}
	if t.Error != nil && t.Error.Times == 0 {
		return nil
	}
	if !t.StopReason.Known() {
		return fmt.Errorf("stop_reason %q is not one of the interface", t.StopReason)
	}
	calls := 0
	for j, b := range t.Blocks {
		switch b.Kind {
		case model.BlockText:
		case model.BlockOpaque:
			if len(b.Opaque) == 0 {
				return fmt.Errorf("block %d is opaque and holds nothing", j)
			}
		case model.BlockToolCall:
			if b.ToolCall == nil || b.ToolCall.ID == "" || b.ToolCall.Name == "" || !json.Valid(b.ToolCall.Arguments) {
				return fmt.Errorf("block %d is a tool call without an id, a name, or arguments", j)
			}
			calls++
		default:
			return fmt.Errorf("block %d has the kind %q, which a response does not hold", j, b.Kind)
		}
	}
	if (t.StopReason == model.StopToolUse) != (calls > 0) {
		return errors.New("stop_reason is tool_use exactly when the turn holds a tool call")
	}
	return nil
}

type Provider struct {
	script   Script
	canaries []string

	mu       sync.Mutex
	requests []model.Request
	failed   map[int]int
}

type Option func(*Provider)

// WithCanaries registers strings that no request may hold, such as the key
// of a binding: a request that holds one fails.
func WithCanaries(canaries ...string) Option {
	return func(p *Provider) { p.canaries = append(p.canaries, canaries...) }
}

func New(script Script, options ...Option) *Provider {
	p := &Provider{script: script, failed: map[int]int{}}
	for _, option := range options {
		option(p)
	}
	return p
}

// Requests returns every request received, in order, refused ones included.
func (p *Provider) Requests() []model.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]model.Request(nil), p.requests...)
}

// Call answers with the turn the request has reached. The turn is read from
// the request, so a call that is repeated gets the answer of the first.
func (p *Provider) Call(_ context.Context, r model.Request) (model.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, r)

	if p.heldCanary(r) {
		return model.Response{}, refuse("the request holds a registered canary")
	}
	if id, ok := unansweredCall(r.Messages); ok {
		return model.Response{}, refuse("the request leaves the tool call %s without its result", id)
	}

	index := 0
	for _, m := range r.Messages {
		if m.Role == model.RoleAssistant {
			index++
		}
	}
	if index >= len(p.script.Turns) {
		return model.Response{}, refuse("the script ran out: it holds %d turns and the request asks for turn %d", len(p.script.Turns), index)
	}
	turn := p.script.Turns[index]
	if turn.Error != nil && (turn.Error.Times == 0 || p.failed[index] < turn.Error.Times) {
		p.failed[index]++
		return model.Response{}, &model.Error{Retryable: turn.Error.Retryable, Err: fmt.Errorf("fake: turn %d is scripted to fail", index)}
	}
	return model.Response{
		Blocks:     turn.Blocks,
		StopReason: turn.StopReason,
		Usage:      turn.Usage,
		Cost:       turn.Cost,
		RequestID:  turn.RequestID,
	}, nil
}

func refuse(format string, args ...any) error {
	return &model.Error{Err: fmt.Errorf("fake: "+format, args...)}
}

// heldCanary looks in every field for each canary as written and as JSON
// writes it, since arguments, results, and schemas hold JSON.
func (p *Provider) heldCanary(r model.Request) bool {
	fields := []string{r.Model, r.Instructions, string(r.Parameters)}
	for _, tool := range r.Tools {
		fields = append(fields, tool.Name, tool.Description, string(tool.InputSchema))
	}
	for _, m := range r.Messages {
		for _, b := range m.Blocks {
			fields = append(fields, b.Text, string(b.Opaque))
			if b.ToolCall != nil {
				fields = append(fields, b.ToolCall.ID, b.ToolCall.Name, string(b.ToolCall.Arguments))
			}
			if b.ToolResult != nil {
				fields = append(fields, b.ToolResult.CallID, b.ToolResult.Content)
			}
		}
	}
	for _, canary := range p.canaries {
		if canary == "" {
			continue
		}
		quoted, err := json.Marshal(canary)
		if err != nil {
			continue
		}
		escaped := string(quoted[1 : len(quoted)-1])
		for _, field := range fields {
			if strings.Contains(field, canary) || strings.Contains(field, escaped) {
				return true
			}
		}
	}
	return false
}

// unansweredCall returns a tool call of an assistant message whose result is
// not in the message after it, which is where a provider requires it.
func unansweredCall(messages []model.Message) (string, bool) {
	for i, m := range messages {
		if m.Role != model.RoleAssistant {
			continue
		}
		answered := map[string]bool{}
		if i+1 < len(messages) && messages[i+1].Role == model.RoleUser {
			for _, b := range messages[i+1].Blocks {
				if b.Kind == model.BlockToolResult && b.ToolResult != nil {
					answered[b.ToolResult.CallID] = true
				}
			}
		}
		for _, b := range m.Blocks {
			if b.Kind == model.BlockToolCall && b.ToolCall != nil && !answered[b.ToolCall.ID] {
				return b.ToolCall.ID, true
			}
		}
	}
	return "", false
}
