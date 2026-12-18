// Package guardrail holds the pipeline every model call of a run passes
// through (ADR-0009). It holds no checker yet.
package guardrail

import (
	"context"

	"github.com/AndersonMonteiro/cursus/internal/model"
)

// Next is the call the pipeline wraps: the provider, or the rest of the
// pipeline.
type Next func(ctx context.Context, r model.Request) (model.Response, error)

type Pipeline struct{}

// Call runs the checks on the request, calls next, and runs the checks on
// the response.
func (Pipeline) Call(ctx context.Context, r model.Request, next Next) (model.Response, error) {
	return next(ctx, r)
}
