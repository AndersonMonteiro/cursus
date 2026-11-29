package spec

import (
	"strings"
	"testing"
)

func coverageFaults(t *testing.T, err error) []Fault {
	t.Helper()
	return validationFaults(t, nil, err)
}

func TestCheckCoverageAcceptsDocumentsThatCoverTheSpec(t *testing.T) {
	s := decoded(t, fixture(t, "three_legs.json"))
	if _, err := NewValidator().Validate(s); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if err := CheckCoverage(s, threatModelOf(t, read(t, "threat_model.json"))); err != nil {
		t.Errorf("CheckCoverage: %v", err)
	}
	if err := CheckCoverage(s, threatModelOf(t, read(t, "threat_model_rewritten.json"))); err != nil {
		t.Errorf("CheckCoverage of the rewritten threat model: %v", err)
	}
	if _, err := DecodeDesignRecord(read(t, "design_record.json")); err != nil {
		t.Errorf("DecodeDesignRecord: %v", err)
	}
}

func TestCheckCoverageAcceptsNoThreatWhenNothingAsksForOne(t *testing.T) {
	doc := validDocument(t)
	doc["untrusted_inputs"] = []any{}
	doc["tools"] = object{}
	m := threatModelOf(t, []byte(`{"format":"cursus.threat-model/v1","threats":[]}`))
	if err := CheckCoverage(decoded(t, doc), m); err != nil {
		t.Errorf("CheckCoverage: %v", err)
	}
}

// without drops one concern from every threat of the fixture.
func without(t *testing.T, concern string) *ThreatModel {
	t.Helper()
	doc := fixture(t, "threat_model.json")
	for _, threat := range doc["threats"].([]any) {
		var kept []any
		for _, c := range threat.(object)["concerns"].([]any) {
			if c != concern {
				kept = append(kept, c)
			}
		}
		threat.(object)["concerns"] = kept
	}
	return threatModelOf(t, encode(t, doc))
}

func TestCheckCoverageRefusesWhatHasNoThreat(t *testing.T) {
	cases := []struct {
		name    string
		concern string
		message string
	}{
		{"tool with untrusted_output", "fetch_page", `the tool "fetch_page", which declares untrusted_output`},
		{"tool with a sensitive effect", "refund_order", `the tool "refund_order", which declares a sensitive effect`},
		{"second tool with a sensitive effect", "grant_points", `the tool "grant_points", which declares a sensitive effect`},
		{"private data leg", "private_data", `the leg "private_data"`},
		{"untrusted input leg", "untrusted_input", `the leg "untrusted_input"`},
		{"outbound leg", "outbound", `the leg "outbound"`},
	}
	s := decoded(t, fixture(t, "three_legs.json"))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			faults := coverageFaults(t, CheckCoverage(s, without(t, tc.concern)))
			if len(faults) != 1 || faults[0].Path != "/threats" || !strings.Contains(faults[0].Message, tc.message) {
				t.Errorf("faults = %+v, want one at /threats naming %s", faults, tc.message)
			}
		})
	}
}

func TestCheckCoverageRefusesAnEmptyThreatModelForASpecWithLegs(t *testing.T) {
	s := decoded(t, fixture(t, "three_legs.json"))
	m := threatModelOf(t, []byte(`{"format":"cursus.threat-model/v1","threats":[]}`))
	faults := coverageFaults(t, CheckCoverage(s, m))
	// fetch_page, refund_order, grant_points, and the three legs.
	if len(faults) != 6 {
		t.Errorf("faults = %+v, want 6", faults)
	}
}

func TestCheckCoverageDoesNotCountANamedToolForItsLeg(t *testing.T) {
	doc := fixture(t, "threat_model.json")
	doc["threats"].([]any)[1].(object)["concerns"] = []any{"private_data", "send_email", "lookup_order"}
	s := decoded(t, fixture(t, "three_legs.json"))
	faults := coverageFaults(t, CheckCoverage(s, threatModelOf(t, encode(t, doc))))
	if len(faults) != 1 || !strings.Contains(faults[0].Message, `the leg "outbound"`) {
		t.Errorf("faults = %+v, want the outbound leg uncovered", faults)
	}
}

func TestCheckCoverageRefusesAConcernTheSpecDoesNotDeclare(t *testing.T) {
	cases := []struct {
		name    string
		concern string
	}{
		{"tool that the spec does not declare", "delete_order"},
		{"tool name in another case", "Fetch_Page"},
		{"untrusted input that the spec does not declare", "webhook_body"},
		{"empty entry", ""},
	}
	s := decoded(t, fixture(t, "three_legs.json"))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := fixture(t, "threat_model.json")
			threat := doc["threats"].([]any)[2].(object)
			threat["concerns"] = append(threat["concerns"].([]any), tc.concern)
			faults := coverageFaults(t, CheckCoverage(s, threatModelOf(t, encode(t, doc))))
			if len(faults) != 1 || faults[0].Path != "/threats/2/concerns/2" {
				t.Errorf("faults = %+v, want one at /threats/2/concerns/2", faults)
			}
		})
	}

	t.Run("run_input when the spec declares no untrusted input", func(t *testing.T) {
		doc := fixture(t, "three_legs.json")
		doc["untrusted_inputs"] = []any{}
		faults := coverageFaults(t, CheckCoverage(decoded(t, doc), threatModelOf(t, read(t, "threat_model.json"))))
		if len(faults) != 1 || faults[0].Path != "/threats/0/concerns/0" {
			t.Errorf("faults = %+v, want one at /threats/0/concerns/0", faults)
		}
	})
}

func TestCheckCoverageRefusesARepeatedThreatID(t *testing.T) {
	doc := fixture(t, "threat_model.json")
	doc["threats"].([]any)[2].(object)["id"] = "T1"
	s := decoded(t, fixture(t, "three_legs.json"))
	faults := coverageFaults(t, CheckCoverage(s, threatModelOf(t, encode(t, doc))))
	if len(faults) != 1 || faults[0].Path != "/threats/2/id" {
		t.Errorf("faults = %+v, want one at /threats/2/id", faults)
	}
}
