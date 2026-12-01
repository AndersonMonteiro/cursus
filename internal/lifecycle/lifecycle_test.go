package lifecycle

import (
	"slices"
	"strings"
	"testing"

	"github.com/AndersonMonteiro/cursus/internal/auth"
)

var allStates = append([]State{StateNone}, States...)

var actors = map[string]Actor{
	"spec_author":    Subject{ID: "author-1", Roles: []auth.Role{auth.RoleSpecAuthor}},
	"owner":          Subject{ID: "owner-1", Roles: []auth.Role{auth.RoleOwner}},
	"approver":       Subject{ID: "approver-1", Roles: []auth.Role{auth.RoleApprover}},
	"client_service": Subject{ID: "service-1", Roles: []auth.Role{auth.RoleClientService}},
	"no role":        Subject{ID: "nobody"},
	"control plane":  ControlPlane{},
}

type move struct {
	from, to State
	actor    string
}

// The only transitions of this phase.
var allowed = []move{
	{StateNone, StateDraft, "spec_author"},
	{StateActive, StateSuspended, "owner"},
	{StateActive, StateSuspended, "control plane"},
}

func TestOnlyTheTransitionsOfThisPhaseAreAllowed(t *testing.T) {
	for _, from := range allStates {
		for _, to := range allStates {
			for name, actor := range actors {
				d := Transition(from, to, actor)
				want := slices.Contains(allowed, move{from, to, name})
				if d.Allowed != want {
					t.Errorf("%s -> %s by %s: allowed = %v, want %v (%s)", from, to, name, d.Allowed, want, d.Refusal)
				}
				if !d.Allowed && d.Refusal == "" {
					t.Errorf("%s -> %s by %s: refused without a reason", from, to, name)
				}
				if d.Allowed && d.Refusal != "" {
					t.Errorf("%s -> %s by %s: allowed with a refusal %q", from, to, name, d.Refusal)
				}
			}
		}
	}
}

func TestSuspensionRequiresAReason(t *testing.T) {
	for _, name := range []string{"owner", "control plane"} {
		d := Transition(StateActive, StateSuspended, actors[name])
		if !d.Allowed || !slices.Equal(d.Requires, []Requirement{RequiresReason}) {
			t.Errorf("active -> suspended by %s: %+v, want allowed and requiring a reason", name, d)
		}
	}
}

func TestCreationInDraftRequiresNothingBeyondTheRole(t *testing.T) {
	d := Transition(StateNone, StateDraft, actors["spec_author"])
	if !d.Allowed || len(d.Requires) != 0 {
		t.Errorf("none -> draft: %+v", d)
	}
}

func TestEdgesOfLaterPhasesNameWhatTheyRequire(t *testing.T) {
	cases := []struct {
		from, to State
		requires []Requirement
		phase    string
	}{
		{StateDraft, StateActive, []Requirement{RequiresPassingEvidence}, "phases 4 and 5"},
		{StateSuspended, StateActive, []Requirement{RequiresFreshEvidence}, "phase 5"},
		{StateActive, StateDeprecated, nil, "phase 5"},
		{StateSuspended, StateDeprecated, nil, "phase 5"},
		{StateDraft, StateRetired, []Requirement{RequiresNoActiveCredential}, "phase 7"},
		{StateDeprecated, StateRetired, []Requirement{RequiresNoActiveCredential}, "phase 7"},
	}
	for _, c := range cases {
		d := Transition(c.from, c.to, actors["owner"])
		if d.Allowed {
			t.Errorf("%s -> %s is allowed before %s", c.from, c.to, c.phase)
		}
		if !slices.Equal(d.Requires, c.requires) {
			t.Errorf("%s -> %s requires %v, want %v", c.from, c.to, d.Requires, c.requires)
		}
		if !strings.Contains(d.Refusal, c.phase) {
			t.Errorf("%s -> %s: refusal %q does not name %s", c.from, c.to, d.Refusal, c.phase)
		}
	}
}

func TestAPromotionIsRefusedForEveryActor(t *testing.T) {
	for name, actor := range actors {
		for _, from := range []State{StateDraft, StateSuspended} {
			if d := Transition(from, StateActive, actor); d.Allowed {
				t.Errorf("%s -> active by %s is allowed", from, name)
			}
		}
	}
}

func TestAnEdgeOutsideTheTableIsRefusedBeforeTheRoleIsRead(t *testing.T) {
	d := Transition(StateRetired, StateDraft, actors["owner"])
	if d.Allowed || d.Refusal != "no transition from retired to draft" || d.Requires != nil {
		t.Errorf("retired -> draft: %+v", d)
	}
}

func TestTheRoleIsNamedWhenItIsMissing(t *testing.T) {
	cases := map[move]string{
		{StateNone, StateDraft, "owner"}:                "spec_author",
		{StateActive, StateSuspended, "spec_author"}:    "owner",
		{StateActive, StateSuspended, "no role"}:        "owner",
		{StateNone, StateDraft, "control plane"}:        "spec_author",
		{StateDraft, StateActive, "control plane"}:      "owner",
		{StateActive, StateDeprecated, "control plane"}: "owner",
	}
	for m, role := range cases {
		d := Transition(m.from, m.to, actors[m.actor])
		if d.Allowed || !strings.Contains(d.Refusal, "requires the "+role+" role") {
			t.Errorf("%s -> %s by %s: %+v, want a refusal naming %s", m.from, m.to, m.actor, d, role)
		}
	}
}

func TestParseState(t *testing.T) {
	for _, s := range States {
		if got, err := ParseState(string(s)); err != nil || got != s {
			t.Errorf("ParseState(%q) = %q, %v", s, got, err)
		}
	}
	for _, bad := range []string{"", "none", "Draft", "promoted"} {
		if _, err := ParseState(bad); err == nil {
			t.Errorf("ParseState(%q) accepted", bad)
		}
	}
}

func TestActorNames(t *testing.T) {
	if got := (Subject{ID: "user-1"}).Name(); got != "user-1" {
		t.Errorf("Subject.Name() = %q", got)
	}
	if got := (ControlPlane{}).Name(); got != "control-plane" {
		t.Errorf("ControlPlane.Name() = %q", got)
	}
}
