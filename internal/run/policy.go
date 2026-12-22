package run

import (
	"github.com/AndersonMonteiro/cursus/internal/spec"
	"github.com/AndersonMonteiro/cursus/internal/tool"
)

// ReasonSensitiveEffect is the refusal of the policy, beside the reasons of
// dispatch.
const ReasonSensitiveEffect tool.Reason = "sensitive_effect"

// Policy is evaluated before every call of a tool the spec declares. It
// reads the declarations of the tool and nothing a model wrote.
type Policy interface {
	Evaluate(name string, t spec.Tool) (refused bool, reason tool.Reason, detail string)
}

// RefuseSensitive refuses every call of a tool with a sensitive effect,
// since nothing can approve one yet.
type RefuseSensitive struct{}

func (RefuseSensitive) Evaluate(_ string, t spec.Tool) (bool, tool.Reason, string) {
	if t.Effect.Sensitive != nil {
		return true, ReasonSensitiveEffect, "the tool has a sensitive effect, and no call of it can be approved yet"
	}
	return false, "", ""
}
