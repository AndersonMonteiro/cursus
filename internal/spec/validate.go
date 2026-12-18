package spec

import (
	"encoding/json"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// Validator checks what the schema of the format cannot state: rules that
// read more than one field, and rules that read a registry (ADR-0004).
type Validator struct {
	ToolTypes ToolTypes
	Checkers  Checkers
}

// Result is what validation reports about a spec it accepts.
type Result struct {
	Legs Legs
}

// ValidationError lists every fault that validation found.
type ValidationError struct {
	Faults []Fault
}

func (e *ValidationError) Error() string {
	return "validation refused: " + joinFaults(e.Faults)
}

var (
	agentName    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	toolName     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	resourceType = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

	numericLabel = regexp.MustCompile(`^([0-9]+|0x[0-9a-f]*)$`)
)

// A concerns entry with one of these names has to mean one thing.
var reservedToolNames = []string{legPrivateData, legUntrustedInput, legOutbound, inputRunInput}

// ValidToolName reports whether a name satisfies the naming rule of a tool
// (ADR-0004), whether or not any spec declares it.
func ValidToolName(name string) bool {
	return toolName.MatchString(name) && !slices.Contains(reservedToolNames, name)
}

// Options written out because idna.Lookup documents that its configuration
// may change, which would change the set of accepted hosts.
var hostProfile = idna.New(
	idna.MapForLookup(),
	idna.StrictDomainName(true),
	idna.CheckHyphens(true),
	idna.ValidateLabels(true),
	idna.VerifyDNSLength(true),
	idna.BidiRule(),
)

// Validate returns the legs of a spec that Decode returned, or a
// *ValidationError with every fault.
func (v Validator) Validate(s *Spec) (*Result, error) {
	var found []located
	add := func(message string, location ...string) {
		found = append(found, located{location, message})
	}

	if !agentName.MatchString(s.Name) {
		add("an agent name has lowercase letters, digits, and hyphens, starts with a letter, and has at most 63 characters", "name")
	}
	if s.Budgets.MaxSteps < 1 {
		add("must be at least 1", "budgets", "max_steps")
	}
	if s.Budgets.MaxCost.Amount < 1 {
		add("must be at least 1", "budgets", "max_cost", "amount")
	}

	for _, name := range slices.Sorted(maps.Keys(s.Tools)) {
		tool := s.Tools[name]
		if !toolName.MatchString(name) {
			add("a tool name has lowercase letters, digits, and underscores, starts with a letter, and has at most 63 characters", "tools", name)
		}
		if slices.Contains(reservedToolNames, name) {
			add("a tool is not named "+strconv.Quote(name)+", which a threat model uses for a leg or an untrusted input", "tools", name)
		}
		if v.ToolTypes == nil || !v.ToolTypes.Known(tool.Type) {
			add("tool type "+strconv.Quote(tool.Type)+" is not registered", "tools", name, "type")
		}
		for key, schema := range map[string]json.RawMessage{"input_schema": tool.InputSchema, "output_schema": tool.OutputSchema} {
			for _, f := range dialectFaults(schema) {
				add(f.message, slices.Concat([]string{"tools", name, key}, f.location)...)
			}
		}
		if sensitive := tool.Effect.Sensitive; sensitive != nil {
			if err := resolveArgument(sensitive.Quantity, tool.InputSchema, quantityArgument); err != nil {
				add(err.Error(), "tools", name, "effect", "sensitive", "quantity")
			}
			if p := sensitive.Unit.Pointer; p != nil {
				if err := resolveArgument(*p, tool.InputSchema, unitArgument); err != nil {
					add(err.Error(), "tools", name, "effect", "sensitive", "unit", "pointer")
				}
			}
		}
		for i, resource := range tool.Effect.Resources {
			at := []string{"tools", name, "effect", "resources", strconv.Itoa(i)}
			if !resourceType.MatchString(resource.Type) {
				add("a resource type has lowercase letters, digits, and underscores, starts with a letter, and has at most 63 characters",
					append(slices.Clone(at), "type")...)
			}
			if err := resolveArgument(resource.Pointer, tool.InputSchema, resourceArgument); err != nil {
				add(err.Error(), append(slices.Clone(at), "pointer")...)
			}
		}
	}

	for i, entry := range s.Allowlists.Domains {
		if message := hostFault(entry); message != "" {
			add(message, "allowlists", "domains", strconv.Itoa(i))
		}
	}

	for list, entries := range map[string][]json.RawMessage{"input": s.Guardrails.Input, "output": s.Guardrails.Output} {
		for i, entry := range entries {
			var name string
			if err := json.Unmarshal(entry, &name); err != nil {
				add("a guardrail entry is the name of a checker", "guardrails", list, strconv.Itoa(i))
			} else if v.Checkers == nil || !v.Checkers.Known(name) {
				add("checker "+strconv.Quote(name)+" is not registered", "guardrails", list, strconv.Itoa(i))
			}
		}
	}

	legs := readLegs(s)
	if legs.All() && s.RiskTier != tierHigh {
		add(tierFloorMessage(s.RiskTier, legs), "risk_tier")
	}

	if len(found) > 0 {
		return nil, &ValidationError{Faults: sortedFaults(found)}
	}
	return &Result{Legs: legs}, nil
}

// hostFault reports why entry is not an exact host name, or "".
func hostFault(entry string) string {
	const rule = "a domain is an exact host name"
	switch {
	case entry == "":
		return rule + ": it is empty"
	case strings.Contains(entry, "*"):
		return rule + ": a wildcard is refused"
	case strings.HasSuffix(entry, "."):
		return rule + ": write it without the trailing dot"
	}
	if _, err := netip.ParseAddr(entry); err == nil {
		return rule + ": an IP address is refused"
	}
	ascii, err := hostProfile.ToASCII(entry)
	if err != nil {
		return rule + ", without scheme, port, or path: " + err.Error()
	}
	if ascii != entry {
		return rule + " in lowercase ASCII form: write it as " + ascii
	}
	// URL parsers read a host whose last label is a number, decimal or 0x
	// hexadecimal, as an IPv4 address, whatever the other labels hold.
	if numericLabel.MatchString(entry[strings.LastIndexByte(entry, '.')+1:]) {
		return rule + ": the last label is a number, which reads as an IP address"
	}
	return ""
}
