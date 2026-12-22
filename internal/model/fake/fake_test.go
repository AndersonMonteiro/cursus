package fake

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/AndersonMonteiro/cursus/internal/model"
)

func script(t *testing.T) Script {
	t.Helper()
	s, err := Load("testdata/lookup.json")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return s
}

func user(text string) model.Message {
	return model.Message{Role: model.RoleUser, Blocks: []model.Block{{Kind: model.BlockText, Text: text}}}
}

func assistant(r model.Response) model.Message {
	return model.Message{Role: model.RoleAssistant, Blocks: r.Blocks}
}

func results(r model.Response, content string) model.Message {
	m := model.Message{Role: model.RoleUser}
	for _, call := range r.ToolCalls() {
		m.Blocks = append(m.Blocks, model.Block{Kind: model.BlockToolResult,
			ToolResult: &model.ToolResult{CallID: call.ID, Content: content}})
	}
	return m
}

func wantRefusal(t *testing.T, err error, contains string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the request was answered, want an error holding %q", contains)
	}
	if model.IsRetryable(err) {
		t.Errorf("the error is retryable: %v", err)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Errorf("error = %q, want it to hold %q", err, contains)
	}
}

func TestTheFakeAnswersItsTurnsInOrderAndKeepsEveryRequest(t *testing.T) {
	p := New(script(t))
	ctx := context.Background()

	first := model.Request{Model: "example-model", Messages: []model.Message{user("Where is order A-1001?")}}
	one, err := p.Call(ctx, first)
	if err != nil {
		t.Fatalf("turn 0: %v", err)
	}
	if one.StopReason != model.StopToolUse || one.RequestID != "req-synthetic-1" {
		t.Errorf("turn 0 = %+v, want tool_use from req-synthetic-1", one)
	}
	calls := one.ToolCalls()
	if len(calls) != 1 || calls[0].Name != "lookup_order" || string(calls[0].Arguments) != `{"order_id": "A-1001"}` {
		t.Errorf("turn 0 calls = %+v", calls)
	}
	if one.Blocks[0].Kind != model.BlockOpaque || string(one.Blocks[0].Opaque) != `{"type": "thinking", "signature": "synthetic"}` {
		t.Errorf("the opaque block changed: %+v", one.Blocks[0])
	}
	if one.Usage != (model.Usage{InputTokens: 120, OutputTokens: 30}) || one.Cost != (model.Cost{Micros: 27, Currency: "USD"}) {
		t.Errorf("turn 0 usage = %+v, cost = %+v", one.Usage, one.Cost)
	}

	second := model.Request{Model: "example-model", Messages: []model.Message{
		first.Messages[0], assistant(one), results(one, `{"status":"shipped","total":1200}`)}}
	two, err := p.Call(ctx, second)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if two.StopReason != model.StopEndTurn || two.Blocks[0].Text != "The order A-1001 has shipped." {
		t.Errorf("turn 1 = %+v", two)
	}

	kept := p.Requests()
	if len(kept) != 2 || len(kept[0].Messages) != 1 || len(kept[1].Messages) != 3 {
		t.Errorf("kept %d requests, want the two that were sent", len(kept))
	}
}

func TestARepeatedRequestGetsTheSameTurn(t *testing.T) {
	p := New(script(t))
	r := model.Request{Messages: []model.Message{user("Where is order A-1001?")}}
	for range 3 {
		answer, err := p.Call(context.Background(), r)
		if err != nil {
			t.Fatalf("Call: %v", err)
		}
		if answer.RequestID != "req-synthetic-1" {
			t.Errorf("answered from %s, want the first turn each time", answer.RequestID)
		}
	}
}

func TestAScriptThatRanOutFailsTheRequest(t *testing.T) {
	p := New(script(t))
	one, two := script(t).Turns[0], script(t).Turns[1]
	r := model.Request{Messages: []model.Message{
		user("Where is order A-1001?"),
		{Role: model.RoleAssistant, Blocks: one.Blocks},
		results(model.Response{Blocks: one.Blocks}, "{}"),
		{Role: model.RoleAssistant, Blocks: two.Blocks},
		user("And order A-1002?"),
	}}
	_, err := p.Call(context.Background(), r)
	wantRefusal(t, err, "the script ran out")
	if len(p.Requests()) != 1 {
		t.Errorf("the refused request was not kept")
	}
}

func TestAScriptThatDoesNotDecodeIsRefused(t *testing.T) {
	turn := `{"blocks":[{"kind":"text","text":"done"}],"stop_reason":"end_turn","usage":{},"cost":{}}`
	cases := map[string]string{
		"not JSON":                        `{"format": "cursus.fake-model/v1", "turns": [`,
		"another format":                  `{"format":"cursus.fake-model/v2","turns":[` + turn + `]}`,
		"no format":                       `{"turns":[` + turn + `]}`,
		"an unknown field":                `{"format":"cursus.fake-model/v1","turns":[` + turn + `],"seed":7}`,
		"an unknown field of a turn":      `{"format":"cursus.fake-model/v1","turns":[{"text":"done","stop_reason":"end_turn"}]}`,
		"no turn":                         `{"format":"cursus.fake-model/v1","turns":[]}`,
		"two values":                      `{"format":"cursus.fake-model/v1","turns":[` + turn + `]} {}`,
		"a stop reason of the provider":   `{"format":"cursus.fake-model/v1","turns":[{"stop_reason":"pause_turn"}]}`,
		"a turn without a stop reason":    `{"format":"cursus.fake-model/v1","turns":[{"blocks":[{"kind":"text","text":"done"}]}]}`,
		"a tool call without a name":      `{"format":"cursus.fake-model/v1","turns":[{"blocks":[{"kind":"tool_call","tool_call":{"id":"call-1","arguments":{}}}],"stop_reason":"tool_use"}]}`,
		"a tool call that ends the turn":  `{"format":"cursus.fake-model/v1","turns":[{"blocks":[{"kind":"tool_call","tool_call":{"id":"call-1","name":"lookup_order","arguments":{}}}],"stop_reason":"end_turn"}]}`,
		"tool_use without a tool call":    `{"format":"cursus.fake-model/v1","turns":[{"blocks":[{"kind":"text","text":"done"}],"stop_reason":"tool_use"}]}`,
		"a tool result in a response":     `{"format":"cursus.fake-model/v1","turns":[{"blocks":[{"kind":"tool_result","tool_result":{"call_id":"call-1","content":"{}"}}],"stop_reason":"end_turn"}]}`,
		"an opaque block without content": `{"format":"cursus.fake-model/v1","turns":[{"blocks":[{"kind":"opaque"}],"stop_reason":"end_turn"}]}`,
		"a negative count of failures":    `{"format":"cursus.fake-model/v1","turns":[{"error":{"retryable":true,"times":-1},"stop_reason":"end_turn"}]}`,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if s, err := Decode([]byte(data)); err == nil {
				t.Errorf("Decode accepted the script: %+v", s)
			}
		})
	}
	if _, err := Load("testdata/absent.json"); err == nil {
		t.Errorf("Load accepted a file that does not exist")
	}
}

func TestARequestThatLeavesAToolCallWithoutItsResultFails(t *testing.T) {
	one := model.Response{Blocks: script(t).Turns[0].Blocks}
	question := user("Where is order A-1001?")
	cases := map[string][]model.Message{
		"no message after the call":      {question, assistant(one)},
		"a message without the result":   {question, assistant(one), user("Any news?")},
		"the result of another call":     {question, assistant(one), results(model.Response{Blocks: []model.Block{{Kind: model.BlockToolCall, ToolCall: &model.ToolCall{ID: "call-9"}}}}, "{}")},
		"the result one message too far": {question, assistant(one), user("Any news?"), results(one, "{}")},
	}
	for name, messages := range cases {
		t.Run(name, func(t *testing.T) {
			p := New(script(t))
			_, err := p.Call(context.Background(), model.Request{Messages: messages})
			wantRefusal(t, err, "the tool call call-1 without its result")
		})
	}
}

func TestARequestThatHoldsTheCanaryFails(t *testing.T) {
	const canary = `synthetic-"canary"-key`
	quoted, _ := json.Marshal(canary)
	one := model.Response{Blocks: script(t).Turns[0].Blocks}
	clean := model.Request{Model: "example-model", Instructions: "Look the order up.",
		Messages: []model.Message{user("Where is order A-1001?")}}

	cases := map[string]func(r *model.Request){
		"in the instructions": func(r *model.Request) { r.Instructions += " " + canary },
		"in the model":        func(r *model.Request) { r.Model = canary },
		"in the parameters":   func(r *model.Request) { r.Parameters = json.RawMessage(`{"key":` + string(quoted) + `}`) },
		"in the text of a message": func(r *model.Request) {
			r.Messages = append(r.Messages, user("the key is "+canary))
		},
		"in a tool result": func(r *model.Request) {
			r.Messages = append(r.Messages, assistant(one), results(one, `{"note":`+string(quoted)+`}`))
		},
		"in the arguments of a tool call": func(r *model.Request) {
			call := model.Response{Blocks: []model.Block{{Kind: model.BlockToolCall,
				ToolCall: &model.ToolCall{ID: "call-1", Name: "lookup_order", Arguments: json.RawMessage(`{"order_id":` + string(quoted) + `}`)}}}}
			r.Messages = append(r.Messages, assistant(call), results(call, "{}"))
		},
		"in the description of a tool": func(r *model.Request) {
			r.Tools = []model.Tool{{Name: "lookup_order", Description: canary, InputSchema: json.RawMessage(`{}`)}}
		},
		"in the schema of a tool": func(r *model.Request) {
			r.Tools = []model.Tool{{Name: "lookup_order", InputSchema: json.RawMessage(`{"const":` + string(quoted) + `}`)}}
		},
	}
	for name, place := range cases {
		t.Run(name, func(t *testing.T) {
			p := New(script(t), WithCanaries("another-canary", canary))
			r := clean
			r.Messages = append([]model.Message(nil), clean.Messages...)
			place(&r)
			_, err := p.Call(context.Background(), r)
			wantRefusal(t, err, "a registered canary")
			if strings.Contains(err.Error(), "synthetic-") {
				t.Errorf("the error holds the canary: %v", err)
			}
		})
	}

	p := New(script(t), WithCanaries(canary))
	if _, err := p.Call(context.Background(), clean); err != nil {
		t.Errorf("a request without the canary failed: %v", err)
	}
}

func TestAScriptedErrorFailsTheTurnAsOftenAsItStates(t *testing.T) {
	s, err := Decode([]byte(`{"format":"cursus.fake-model/v1","turns":[
		{"error":{"retryable":true,"times":2},"blocks":[{"kind":"text","text":"done"}],"stop_reason":"end_turn","usage":{},"cost":{}}]}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	p := New(s)
	r := model.Request{Messages: []model.Message{user("Where is order A-1001?")}}
	for attempt := range 2 {
		if _, err := p.Call(context.Background(), r); !model.IsRetryable(err) {
			t.Fatalf("attempt %d: err = %v, want a retryable error", attempt, err)
		}
	}
	answer, err := p.Call(context.Background(), r)
	if err != nil || answer.StopReason != model.StopEndTurn {
		t.Errorf("third attempt = %+v, %v; want the answer", answer, err)
	}

	s, err = Decode([]byte(`{"format":"cursus.fake-model/v1","turns":[{"error":{"retryable":false}}]}`))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	p = New(s)
	for range 2 {
		_, err := p.Call(context.Background(), r)
		wantRefusal(t, err, "scripted to fail")
	}
}
