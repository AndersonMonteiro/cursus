package binding

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/tool"
)

// Source gives dispatch the current binding of a tool. It reads the latest
// revision at each call, so a binding changed during a run serves the next
// call of that run.
type Source struct {
	pool *pgxpool.Pool
}

func NewSource(pool *pgxpool.Pool) *Source {
	return &Source{pool: pool}
}

func (s *Source) Binding(ctx context.Context, tenant, agent, set, name string) (tool.Binding, bool, error) {
	r, found, err := latestRevision(ctx, s.pool, tenant, agent, set, name)
	if err != nil || !found || r.Removed {
		return tool.Binding{}, false, err
	}
	return tool.Binding{URL: *r.URL, SecretRef: *r.SecretRef}, true, nil
}
