package spec

import (
	"maps"
	"slices"
	"strconv"
)

// CheckCoverage returns nil when the threat model covers what the spec
// declares, or a *ValidationError whose paths point into the threat model.
// The spec is one that Validate accepted.
func CheckCoverage(s *Spec, m *ThreatModel) error {
	var found []located
	add := func(message string, location ...string) {
		found = append(found, located{location, message})
	}

	legs := readLegs(s)
	named := map[string]bool{}
	ids := map[string]bool{}
	for i, threat := range m.Threats {
		if ids[threat.ID] {
			add("threat id "+strconv.Quote(threat.ID)+" is repeated", "threats", strconv.Itoa(i), "id")
		}
		ids[threat.ID] = true

		for j, concern := range threat.Concerns {
			_, tool := s.Tools[concern]
			leg := concern == legPrivateData || concern == legUntrustedInput || concern == legOutbound
			if !tool && !leg && !slices.Contains(s.UntrustedInputs, concern) {
				add(strconv.Quote(concern)+" is not a tool or an untrusted input that the spec declares, nor a leg of the structural check",
					"threats", strconv.Itoa(i), "concerns", strconv.Itoa(j))
			}
			named[concern] = true
		}
	}

	for _, name := range slices.Sorted(maps.Keys(s.Tools)) {
		tool := s.Tools[name]
		if tool.UntrustedOutput && !named[name] {
			add("no threat concerns the tool "+strconv.Quote(name)+", which declares untrusted_output", "threats")
		}
		if tool.Effect.Sensitive != nil && !named[name] {
			add("no threat concerns the tool "+strconv.Quote(name)+", which declares a sensitive effect", "threats")
		}
	}
	for _, leg := range []struct {
		name    string
		present bool
	}{
		{legPrivateData, legs.PrivateData.Present()},
		{legUntrustedInput, legs.UntrustedInput.Present()},
		{legOutbound, legs.Outbound.Present()},
	} {
		if leg.present && !named[leg.name] {
			add("no threat concerns the leg "+strconv.Quote(leg.name)+", which the spec has", "threats")
		}
	}

	if len(found) > 0 {
		return &ValidationError{Faults: sortedFaults(found)}
	}
	return nil
}
