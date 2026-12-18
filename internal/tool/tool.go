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
	"log/slog"
	"strconv"

	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// Adapter carries out the calls of one tool type. The text of an error it
// returns is not given to the model.
type Adapter interface {
	Call(ctx context.Context, c Call) (json.RawMessage, error)
}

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

type Credential struct {
	Token string
}

const redacted = "[redacted]"

func (Credential) String() string { return redacted }

func (Credential) GoString() string { return redacted }

func (Credential) LogValue() slog.Value { return slog.StringValue(redacted) }

// CredentialError is returned by a source of credentials to end the call as
// failed with Reason. Its text reaches no result.
type CredentialError struct {
	Reason Reason
}

func (e *CredentialError) Error() string {
	return "tool: no credential was issued: " + string(e.Reason)
}

type Bindings interface {
	Binding(ctx context.Context, tenant, agent, set, tool string) (Binding, bool, error)
}

type Credentials interface {
	Credential(ctx context.Context, r Request, b Binding) (Credential, error)
}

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
func IdempotencyKey(tenant, run string, step int) string {
	var preimage []byte
	for _, field := range []string{"cursus.idempotency/v1", tenant, run, strconv.Itoa(step)} {
		preimage = fmt.Appendf(preimage, "%d:%s,", len(field), field)
	}
	sum := sha256.Sum256(preimage)
	return hex.EncodeToString(sum[:])
}
