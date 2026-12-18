// Package credential issues the credential an agent presents to a tool: a
// run token, minted for one call and recorded when it is issued (ADR-0011).
package credential

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/tool"
)

const (
	Lifetime = 60 * time.Second
	// MinKeyBytes is the key size RFC 7518 section 3.2 requires for HS256.
	MinKeyBytes     = 32
	KindRunToken    = "run_token"
	EnvSecretPrefix = "CURSUS_SECRET_" // #nosec G101 -- prefix of a variable name, not a credential
	ActionIssued    = "credential.issued"

	issuerClaim = "cursus"
	actor       = "worker"
)

// Resolver gives the key a secret reference names. found is false when the
// reference names nothing, which ends the call; err is for a store that
// could not be read, which the caller retries.
type Resolver interface {
	Resolve(ctx context.Context, ref string) (key []byte, found bool, err error)
}

// EnvResolver reads the key of a reference from the environment of the
// process, as a raw string.
type EnvResolver struct {
	getenv func(string) string
}

// NewEnvResolver returns a resolver over getenv, which is os.Getenv outside
// tests.
func NewEnvResolver(getenv func(string) string) EnvResolver {
	return EnvResolver{getenv: getenv}
}

func (r EnvResolver) Resolve(_ context.Context, ref string) ([]byte, bool, error) {
	value := r.getenv(EnvSecretPrefix + ref)
	if value == "" {
		return nil, false, nil
	}
	return []byte(value), true, nil
}

type claims struct {
	jwt.RegisteredClaims
	Tenant  string          `json:"tenant"`
	Agent   string          `json:"agent"`
	Version string          `json:"version"`
	Run     string          `json:"run"`
	Step    int             `json:"step"`
	Tool    string          `json:"tool"`
	EndUser json.RawMessage `json:"end_user,omitempty"`
}

// Issuer is the source of credentials of dispatch.
type Issuer struct {
	pool    *pgxpool.Pool
	audit   audit.Appender
	secrets Resolver
	now     func() time.Time
	logger  *slog.Logger
}

// NewIssuer returns an issuer that records each issue through pool. now is
// time.Now outside tests.
func NewIssuer(pool *pgxpool.Pool, appender audit.Appender, secrets Resolver, now func() time.Time, logger *slog.Logger) *Issuer {
	return &Issuer{pool: pool, audit: appender, secrets: secrets, now: now, logger: logger}
}

// Credential mints the run token of one call and records the issue with its
// audit entry in one transaction. A reference that resolves to nothing and a
// key that is too short end the call with a *tool.CredentialError.
func (i *Issuer) Credential(ctx context.Context, r tool.Request, b tool.Binding) (tool.Credential, error) {
	key, found, err := i.secrets.Resolve(ctx, b.SecretRef)
	switch {
	case err != nil:
		return tool.Credential{}, fmt.Errorf("credential: resolve the secret of the binding: %w", err)
	case !found:
		return i.end(ctx, r, b, tool.ReasonNoSecret)
	case len(key) < MinKeyBytes:
		return i.end(ctx, r, b, tool.ReasonKeyTooShort)
	}

	id, err := newID()
	if err != nil {
		return tool.Credential{}, err
	}
	// A token states its times in seconds, and the row states the same ones.
	issued := i.now().UTC().Truncate(time.Second)
	expires := issued.Add(Lifetime)

	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuerClaim,
			ID:        id,
			IssuedAt:  jwt.NewNumericDate(issued),
			ExpiresAt: jwt.NewNumericDate(expires),
		},
		Tenant:  r.Tenant,
		Agent:   r.Agent,
		Version: r.Version,
		Run:     r.Run,
		Step:    r.Step,
		Tool:    r.Tool,
		EndUser: r.EndUser,
	}).SignedString(key)
	if err != nil {
		return tool.Credential{}, fmt.Errorf("credential: sign the run token: %w", err)
	}

	err = pgx.BeginFunc(ctx, i.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO control.credentials
			   (tenant, id, kind, agent, version, run, step, tool, binding_set, issued_at, expires_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			r.Tenant, id, KindRunToken, r.Agent, r.Version, r.Run, r.Step, r.Tool, r.Set, issued, expires)
		if err != nil {
			return fmt.Errorf("insert the credential: %w", err)
		}
		_, err = i.audit.Append(ctx, tx, audit.Entry{
			Tenant: r.Tenant,
			Actor:  actor,
			Action: ActionIssued,
			Refs: map[string]string{
				"credential": id,
				"agent":      r.Agent,
				"version":    r.Version,
				"run":        r.Run,
				"step":       strconv.Itoa(r.Step),
				"tool":       r.Tool,
				"set":        r.Set,
			},
		})
		return err
	})
	if err != nil {
		return tool.Credential{}, fmt.Errorf("credential: record the issue: %w", err)
	}
	return tool.Credential{Token: token}, nil
}

// end logs the reference by name, since the result of the call does not
// carry it and an operator has to find the variable.
func (i *Issuer) end(ctx context.Context, r tool.Request, b tool.Binding, reason tool.Reason) (tool.Credential, error) {
	i.logger.WarnContext(ctx, "credential not issued",
		"reason", string(reason), "tenant", r.Tenant, "agent", r.Agent, "run", r.Run, "step", r.Step,
		"tool", r.Tool, "set", r.Set, "secret_ref", b.SecretRef)
	return tool.Credential{}, &tool.CredentialError{Reason: reason}
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("credential: generate an identifier: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
