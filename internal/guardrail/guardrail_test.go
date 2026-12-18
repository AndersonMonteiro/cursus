package guardrail

import (
	"context"
	"errors"
	"testing"

	"github.com/AndersonMonteiro/cursus/internal/model"
)

func TestTheEmptyPipelinePassesTheCallAndItsAnswerUnchanged(t *testing.T) {
	sent := model.Request{Model: "example-model", Instructions: "Look the order up."}
	answer := model.Response{StopReason: model.StopEndTurn, RequestID: "req-synthetic-1"}
	calls := 0
	got, err := Pipeline{}.Call(context.Background(), sent, func(_ context.Context, r model.Request) (model.Response, error) {
		calls++
		if r.Model != sent.Model || r.Instructions != sent.Instructions {
			t.Errorf("the provider received %+v, want the request as sent", r)
		}
		return answer, nil
	})
	if err != nil || got.RequestID != answer.RequestID || calls != 1 {
		t.Errorf("Call = %+v, %v after %d calls; want the answer after one", got, err, calls)
	}
}

func TestTheEmptyPipelineReturnsTheErrorOfTheProvider(t *testing.T) {
	failure := &model.Error{Retryable: true, Err: errors.New("overloaded")}
	_, err := Pipeline{}.Call(context.Background(), model.Request{}, func(context.Context, model.Request) (model.Response, error) {
		return model.Response{}, failure
	})
	if !model.IsRetryable(err) {
		t.Errorf("err = %v, want the retryable error of the provider", err)
	}
}
