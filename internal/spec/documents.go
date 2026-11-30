package spec

import (
	_ "embed"
	"fmt"
)

const (
	ThreatModelFormat  = "cursus.threat-model/v1"
	DesignRecordFormat = "cursus.design-record/v1"
)

//go:embed threat_model.schema.json
var threatModelSchemaJSON []byte

//go:embed design_record.schema.json
var designRecordSchemaJSON []byte

var (
	compiledThreatModelSchema  = compile("threat_model.schema.json", threatModelSchemaJSON)
	compiledDesignRecordSchema = compile("design_record.schema.json", designRecordSchemaJSON)
)

type ThreatModel struct {
	Format  string   `json:"format"`
	Threats []Threat `json:"threats"`
}

type Threat struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Concerns    []string `json:"concerns"`
	References  []string `json:"references"`
	Mitigations []string `json:"mitigations"`
}

type DesignRecord struct {
	Format     string `json:"format"`
	Autonomy   string `json:"autonomy"`
	RunShape   string `json:"run_shape"`
	Budgets    string `json:"budgets"`
	Allowlists string `json:"allowlists"`
	Flow       string `json:"flow"`
}

// DecodeThreatModel returns the threat model that data holds, or a
// *DecodeError with every fault, under the same refusals as Decode.
func DecodeThreatModel(data []byte) (*ThreatModel, error) {
	return decode[ThreatModel](ThreatModelFormat, compiledThreatModelSchema, data)
}

// DecodeDesignRecord returns the design record that data holds, or a
// *DecodeError with every fault, under the same refusals as Decode.
func DecodeDesignRecord(data []byte) (*DesignRecord, error) {
	return decode[DesignRecord](DesignRecordFormat, compiledDesignRecordSchema, data)
}

// Digest identifies the content of a threat model that DecodeThreatModel
// returned: two writings of one document give one digest.
func (m *ThreatModel) Digest() (string, error) { return documentDigest(m) }

// Digest identifies the content of a design record that DecodeDesignRecord
// returned: two writings of one document give one digest.
func (r *DesignRecord) Digest() (string, error) { return documentDigest(r) }

func documentDigest(v any) (string, error) {
	doc, err := canonical(v)
	if err != nil {
		return "", fmt.Errorf("canonical form of the document: %w", err)
	}
	return digest(doc), nil
}
