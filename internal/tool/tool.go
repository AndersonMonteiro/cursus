// Package tool holds the contract every tool type follows, the registry of
// the adapters of each type, and the dispatch of one call (ADR-0008).
package tool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// Adapter carries out the calls of one tool type. An error it returns fails
// the call; what it returns otherwise is checked against the output schema.
type Adapter interface {
	Call(ctx context.Context, c Call) (json.RawMessage, error)
}

// Call is what an adapter receives.
type Call struct {
	Name           string
	Tool           spec.Tool
	Arguments      json.RawMessage
	Binding        Binding
	Credential     Credential
	IdempotencyKey string
}

// Binding holds the fields of the http type. The fields of another type
// enter with its ADR.
type Binding struct {
	URL       string
	SecretRef string
}

// Credential is what the agent presents to the tool for one call.
type Credential struct {
	Token string
}

// Bindings answers the binding of one tool in one set, and whether the set
// has one.
type Bindings interface {
	Binding(ctx context.Context, tenant, agent, set, tool string) (Binding, bool, error)
}

// Credentials issues the credential of one call.
type Credentials interface {
	Credential(ctx context.Context, r Request, b Binding) (Credential, error)
}

// Registry holds one adapter per tool type.
type Registry struct {
	adapters map[string]Adapter
}

func NewRegistry() *Registry {
	return &Registry{adapters: map[string]Adapter{}}
}

// Register is called while a process starts, before any dispatch.
func (r *Registry) Register(toolType string, a Adapter) error {
	if toolType == "" || a == nil {
		return errors.New("tool: a registration names a type and an adapter")
	}
	if _, taken := r.adapters[toolType]; taken {
		return fmt.Errorf("tool: type %q already has an adapter", toolType)
	}
	r.adapters[toolType] = a
	return nil
}

// IdempotencyKey is the key every dispatch of one step of one run carries.
// Its derivation is fixed by ADR-0008: changing it gives a retried call a
// key the tool has not seen.
func IdempotencyKey(run string, step int) string {
	var preimage []byte
	for _, field := range []string{"cursus.idempotency/v1", run, strconv.Itoa(step)} {
		preimage = fmt.Appendf(preimage, "%d:%s,", len(field), field)
	}
	sum := sha256.Sum256(preimage)
	return hex.EncodeToString(sum[:])
}
