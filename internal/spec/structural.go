package spec

import (
	"maps"
	"slices"
	"strings"
)

const (
	tierHigh = "high"
	kindSend = "send"

	legPrivateData    = "private_data"
	legUntrustedInput = "untrusted_input"
	legOutbound       = "outbound"

	inputRunInput = "run_input"
)

// Leg lists what makes one leg of the structural check present: the tools and
// the untrusted inputs whose declarations form it, each sorted.
type Leg struct {
	Tools  []string
	Inputs []string
}

func (l Leg) Present() bool { return len(l.Tools) > 0 || len(l.Inputs) > 0 }

// Legs holds the three legs of the structural check as a spec declares them.
type Legs struct {
	PrivateData    Leg
	UntrustedInput Leg
	Outbound       Leg
}

func (l Legs) All() bool {
	return l.PrivateData.Present() && l.UntrustedInput.Present() && l.Outbound.Present()
}

func readLegs(s *Spec) Legs {
	var legs Legs
	for _, name := range slices.Sorted(maps.Keys(s.Tools)) {
		tool := s.Tools[name]
		if tool.PrivateData {
			legs.PrivateData.Tools = append(legs.PrivateData.Tools, name)
		}
		if tool.UntrustedOutput {
			legs.UntrustedInput.Tools = append(legs.UntrustedInput.Tools, name)
		}
		if tool.Effect.Kind == kindSend {
			legs.Outbound.Tools = append(legs.Outbound.Tools, name)
		}
	}
	legs.UntrustedInput.Inputs = asSet(s.UntrustedInputs)
	return legs
}

func tierFloorMessage(declared string, legs Legs) string {
	return "declares " + declared + " while the spec combines private data (" + describe(legs.PrivateData) +
		"), untrusted input (" + describe(legs.UntrustedInput) + "), and an outbound channel (" +
		describe(legs.Outbound) + "), which requires " + tierHigh
}

func describe(l Leg) string {
	var parts []string
	if len(l.Inputs) > 0 {
		parts = append(parts, "inputs "+strings.Join(l.Inputs, ", "))
	}
	if len(l.Tools) > 0 {
		parts = append(parts, "tools "+strings.Join(l.Tools, ", "))
	}
	return strings.Join(parts, "; ")
}
