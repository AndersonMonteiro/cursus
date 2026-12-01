// Package lifecycle holds the states of a version and the one function that
// decides whether a transition between them is allowed (ADR-0007).
package lifecycle

import (
	"fmt"

	"github.com/AndersonMonteiro/cursus/internal/auth"
)

type State string

const (
	// StateNone is the state of a version that does not exist yet.
	StateNone       State = "none"
	StateDraft      State = "draft"
	StateActive     State = "active"
	StateSuspended  State = "suspended"
	StateDeprecated State = "deprecated"
	StateRetired    State = "retired"
)

// States lists the states a stored version can be in, in the order of the
// lifecycle.
var States = []State{StateDraft, StateActive, StateSuspended, StateDeprecated, StateRetired}

// ParseState rejects any value outside the five stored states.
func ParseState(value string) (State, error) {
	for _, s := range States {
		if State(value) == s {
			return s, nil
		}
	}
	return "", fmt.Errorf("unknown state %q", value)
}

// Actor is who asks for a transition: a subject of the API or the control
// plane itself.
type Actor interface {
	Name() string
	HasRole(auth.Role) bool
}

// Subject is a caller of the API, identified by its claims.
type Subject struct {
	ID    string
	Roles []auth.Role
}

func (s Subject) Name() string { return s.ID }

func (s Subject) HasRole(role auth.Role) bool {
	return auth.Claims{Roles: s.Roles}.HasAnyRole(role)
}

// ControlPlane acts without a subject, as when evidence fails or expires.
type ControlPlane struct{}

func (ControlPlane) Name() string { return "control-plane" }

func (ControlPlane) HasRole(auth.Role) bool { return false }

// Requirement names a condition a transition has beyond the actor.
type Requirement string

const (
	RequiresReason             Requirement = "a reason"
	RequiresPassingEvidence    Requirement = "passing evaluation evidence bound to the version hash"
	RequiresFreshEvidence      Requirement = "fresh passing evaluation evidence bound to the version hash"
	RequiresNoActiveCredential Requirement = "no credential of the version remains active" // #nosec G101 -- the name of a condition, not a credential
)

// Decision is the answer of Transition. A refused transition carries the
// reason; one whose conditions a later phase builds also lists them.
type Decision struct {
	Allowed  bool
	Requires []Requirement
	Refusal  string
}

type edge struct {
	from, to     State
	owner        bool // an owner may ask; otherwise a spec_author
	controlPlane bool // the control plane may ask
	requires     []Requirement
	builtIn      string // "" when this phase builds the conditions
}

// The table under "States and transitions" of the phase 1 plan.
var edges = []edge{
	{from: StateNone, to: StateDraft},
	{from: StateDraft, to: StateActive, owner: true, requires: []Requirement{RequiresPassingEvidence}, builtIn: "phases 4 and 5"},
	{from: StateActive, to: StateSuspended, owner: true, controlPlane: true, requires: []Requirement{RequiresReason}},
	{from: StateSuspended, to: StateActive, owner: true, requires: []Requirement{RequiresFreshEvidence}, builtIn: "phase 5"},
	{from: StateActive, to: StateDeprecated, owner: true, builtIn: "phase 5"},
	{from: StateSuspended, to: StateDeprecated, owner: true, builtIn: "phase 5"},
	{from: StateDraft, to: StateRetired, owner: true, requires: []Requirement{RequiresNoActiveCredential}, builtIn: "phase 7"},
	{from: StateDeprecated, to: StateRetired, owner: true, requires: []Requirement{RequiresNoActiveCredential}, builtIn: "phase 7"},
}

// Transition answers whether actor may move a version from one state to
// another and what the move requires. A transition whose conditions a later
// phase builds is refused and names them.
func Transition(from, to State, actor Actor) Decision {
	for _, e := range edges {
		if e.from != from || e.to != to {
			continue
		}
		role := auth.RoleSpecAuthor
		if e.owner {
			role = auth.RoleOwner
		}
		if !actor.HasRole(role) && (!e.controlPlane || !isControlPlane(actor)) {
			return Decision{Refusal: fmt.Sprintf("%s to %s requires the %s role", from, to, role)}
		}
		if e.builtIn != "" {
			return Decision{Requires: e.requires,
				Refusal: fmt.Sprintf("%s to %s is built in %s", from, to, e.builtIn)}
		}
		return Decision{Allowed: true, Requires: e.requires}
	}
	return Decision{Refusal: fmt.Sprintf("no transition from %s to %s", from, to)}
}

func isControlPlane(actor Actor) bool {
	_, ok := actor.(ControlPlane)
	return ok
}
