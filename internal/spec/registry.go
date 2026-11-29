package spec

import "slices"

// ToolTypes is the registry of tool types that validation reads.
type ToolTypes interface {
	Known(toolType string) bool
}

// Checkers is the registry of guardrail checkers that validation reads.
type Checkers interface {
	Known(name string) bool
}

type names []string

func (n names) Known(name string) bool { return slices.Contains(n, name) }

// NewValidator returns a validator with the registries of this phase: the
// tool type http and no checker (ADR-0004).
func NewValidator() Validator {
	return Validator{ToolTypes: names{"http"}, Checkers: names{}}
}
