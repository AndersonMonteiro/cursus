// Package spec holds the format of an agent spec and of the two documents
// bound to a version: their Go types, their JSON Schemas, the decoding that
// refuses a document outside its format, and the validation of a spec.
package spec

import "encoding/json"

const Format = "cursus.agent/v1"

// A field is a pointer, or a list written with omitempty, only where the
// format lets it be absent. The test that compares these types with the
// schema relies on that.
type Spec struct {
	Format          string          `json:"format"`
	Name            string          `json:"name"`
	Task            Task            `json:"task"`
	Instructions    string          `json:"instructions"`
	Run             Run             `json:"run"`
	Model           Model           `json:"model"`
	RiskTier        string          `json:"risk_tier"`
	UntrustedInputs []string        `json:"untrusted_inputs"`
	Budgets         Budgets         `json:"budgets"`
	Tools           map[string]Tool `json:"tools"`
	Allowlists      Allowlists      `json:"allowlists"`
	Policies        Policies        `json:"policies"`
	Guardrails      Guardrails      `json:"guardrails"`
	Memory          Memory          `json:"memory"`
}

type Task struct {
	Description      string `json:"description"`
	SuccessCriterion string `json:"success_criterion"`
}

type Run struct {
	Shape string `json:"shape"`
}

type Model struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
	// Raw, like the tool schemas: the version hash reads them as written.
	Parameters json.RawMessage `json:"parameters"`
}

type Budgets struct {
	MaxSteps int64   `json:"max_steps"`
	MaxCost  MaxCost `json:"max_cost"`
}

type MaxCost struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

type Tool struct {
	Type            string          `json:"type"`
	Description     string          `json:"description"`
	InputSchema     json.RawMessage `json:"input_schema"`
	OutputSchema    json.RawMessage `json:"output_schema"`
	Effect          Effect          `json:"effect"`
	PrivateData     bool            `json:"private_data"`
	UntrustedOutput bool            `json:"untrusted_output"`
}

type Effect struct {
	Kind      string     `json:"kind"`
	Sensitive *Sensitive `json:"sensitive,omitempty"`
	Resources []Resource `json:"resources,omitempty"`
}

// Resource names where a call carries the identifier of something the tool
// touches: Pointer is a JSON Pointer into the arguments (ADR-0008).
type Resource struct {
	Type    string `json:"type"`
	Pointer string `json:"pointer"`
}

type Sensitive struct {
	Quantity string `json:"quantity"`
	Unit     Unit   `json:"unit"`
}

// Exactly one of the two is set.
type Unit struct {
	Pointer *string `json:"pointer,omitempty"`
	Const   *string `json:"const,omitempty"`
}

type Allowlists struct {
	Domains []string `json:"domains"`
}

type Policies struct {
	Approval            Approval            `json:"approval"`
	SensitiveOperations SensitiveOperations `json:"sensitive_operations"`
}

// Without fields until the mechanism that reads each one adds them (ADR-0003).
type Approval struct{}

type SensitiveOperations struct{}

type Memory struct{}

type Guardrails struct {
	// Raw elements: the shape of a checker entry is not decided yet.
	Input  []json.RawMessage `json:"input"`
	Output []json.RawMessage `json:"output"`
}
