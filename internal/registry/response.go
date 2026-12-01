package registry

import (
	"encoding/json"
	"time"

	"github.com/AndersonMonteiro/cursus/internal/lifecycle"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

type agentResponse struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
}

type documentResponse struct {
	Digest   string `json:"digest"`
	Revision int32  `json:"revision"`
}

type versionResponse struct {
	Agent        string           `json:"agent"`
	Hash         string           `json:"hash"`
	State        lifecycle.State  `json:"state"`
	CreatedAt    time.Time        `json:"created_at"`
	CreatedBy    string           `json:"created_by"`
	Supersedes   *string          `json:"supersedes"`
	ChangeReason *string          `json:"change_reason"`
	ThreatModel  documentResponse `json:"threat_model"`
	DesignRecord documentResponse `json:"design_record"`
	Spec         json.RawMessage  `json:"spec,omitempty"`
}

type legResponse struct {
	Present bool     `json:"present"`
	Tools   []string `json:"tools"`
	Inputs  []string `json:"inputs"`
}

type legsResponse struct {
	PrivateData    legResponse `json:"private_data"`
	UntrustedInput legResponse `json:"untrusted_input"`
	Outbound       legResponse `json:"outbound"`
}

type dryRunResponse struct {
	Hash             string       `json:"hash"`
	Legs             legsResponse `json:"legs"`
	DocumentsChecked bool         `json:"documents_checked"`
}

func toAgentResponse(a agentRow) agentResponse {
	return agentResponse(a)
}

// toVersionResponse writes the version; the spec is included only when
// withSpec is set, which the list endpoint leaves out.
func toVersionResponse(v versionRow, withSpec bool) versionResponse {
	out := versionResponse{
		Agent:        v.Agent,
		Hash:         v.Hash,
		State:        v.State,
		CreatedAt:    v.CreatedAt,
		CreatedBy:    v.CreatedBy,
		Supersedes:   v.Supersedes,
		ChangeReason: v.ChangeReason,
		ThreatModel:  documentResponse(v.ThreatModel),
		DesignRecord: documentResponse(v.DesignRecord),
	}
	if withSpec {
		out.Spec = v.Spec
	}
	return out
}

func toLegsResponse(legs spec.Legs) legsResponse {
	leg := func(l spec.Leg) legResponse {
		return legResponse{Present: l.Present(), Tools: orEmpty(l.Tools), Inputs: orEmpty(l.Inputs)}
	}
	return legsResponse{PrivateData: leg(legs.PrivateData), UntrustedInput: leg(legs.UntrustedInput), Outbound: leg(legs.Outbound)}
}

// A nil slice would be written as null.
func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
