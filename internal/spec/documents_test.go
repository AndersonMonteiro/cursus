package spec

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

// Computed outside Go from the two fixtures, with the keys sorted before
// JSON.stringify, which is what RFC 8785 specifies.
const (
	threatModelDigest  = "sha256:268f7fc84624d3f2e10cd47f142d53aa6568c2b4602b38a8566cb9a5f4995f93"
	designRecordDigest = "sha256:3360cccb21bba0d82f0d090ca0b6973f72faec928bd4d940ade4533753c5987c"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func threatModelOf(t *testing.T, data []byte) *ThreatModel {
	t.Helper()
	m, err := DecodeThreatModel(data)
	if err != nil {
		t.Fatalf("DecodeThreatModel: %v", err)
	}
	return m
}

func documentFaults(t *testing.T, err error, format string) []Fault {
	t.Helper()
	if err == nil {
		t.Fatal("the document was accepted")
	}
	var derr *DecodeError
	if !errors.As(err, &derr) {
		t.Fatalf("error is %T, want *DecodeError: %v", err, err)
	}
	if derr.Format != format {
		t.Errorf("error names the format %q, want %q", derr.Format, format)
	}
	return derr.Faults
}

func TestDocumentDigestIsTheSameForTwoWritings(t *testing.T) {
	digestOf := map[string]func(t *testing.T, data []byte) string{
		"threat_model": func(t *testing.T, data []byte) string {
			d, err := threatModelOf(t, data).Digest()
			if err != nil {
				t.Fatal(err)
			}
			return d
		},
		"design_record": func(t *testing.T, data []byte) string {
			r, err := DecodeDesignRecord(data)
			if err != nil {
				t.Fatalf("DecodeDesignRecord: %v", err)
			}
			d, err := r.Digest()
			if err != nil {
				t.Fatal(err)
			}
			return d
		},
	}
	want := map[string]string{"threat_model": threatModelDigest, "design_record": designRecordDigest}

	for name, digestOf := range digestOf {
		t.Run(name, func(t *testing.T) {
			written, rewritten := read(t, name+".json"), read(t, name+"_rewritten.json")
			if bytes.Equal(written, rewritten) {
				t.Fatal("the two fixtures are the same bytes")
			}
			got := digestOf(t, written)
			if got != want[name] {
				t.Errorf("digest = %s, want %s as computed outside Go", got, want[name])
			}
			if again := digestOf(t, rewritten); again != got {
				t.Errorf("digest of the rewritten document = %s, want %s", again, got)
			}
		})
	}
}

func TestDocumentDigestChangesWithTheContent(t *testing.T) {
	seen := map[string]string{threatModelDigest: "the fixture"}
	cases := map[string]func(doc object){
		"a mitigation reworded": func(doc object) {
			doc["threats"].([]any)[2].(object)["mitigations"] = []any{"None."}
		},
		"a concern removed": func(doc object) {
			doc["threats"].([]any)[1].(object)["concerns"] = []any{"private_data", "outbound", "send_email"}
		},
		"two concerns in another order": func(doc object) {
			doc["threats"].([]any)[2].(object)["concerns"] = []any{"grant_points", "refund_order"}
		},
		"a threat removed": func(doc object) {
			doc["threats"] = doc["threats"].([]any)[:2]
		},
	}
	for name, mutate := range cases {
		doc := fixture(t, "threat_model.json")
		mutate(doc)
		d, err := threatModelOf(t, encode(t, doc)).Digest()
		if err != nil {
			t.Fatal(err)
		}
		if other, dup := seen[d]; dup {
			t.Errorf("%s has the digest of %s", name, other)
		}
		seen[d] = name
	}
}

func TestDocumentsRefuseU0000(t *testing.T) {
	if _, err := DecodeThreatModel([]byte(`{"format":"cursus.threat-model/v1","threats":[{"id":"T\u00001","title":"t","description":"d","concerns":["outbound"],"references":[],"mitigations":[]}]}`)); err == nil {
		t.Error("DecodeThreatModel accepted U+0000")
	} else if !strings.Contains(err.Error(), "/threats/0/id: holds U+0000") {
		t.Errorf("DecodeThreatModel: %v", err)
	}
	if _, err := DecodeDesignRecord([]byte(`{"format":"cursus.design-record/v1","autonomy":"a\u0000","run_shape":"r","budgets":"b","allowlists":"l","flow":"f"}`)); err == nil {
		t.Error("DecodeDesignRecord accepted U+0000")
	} else if !strings.Contains(err.Error(), "/autonomy: holds U+0000") {
		t.Errorf("DecodeDesignRecord: %v", err)
	}
}

func TestDecodeDesignRecordRefusesAMissingOrEmptySection(t *testing.T) {
	for _, section := range []string{"autonomy", "run_shape", "budgets", "allowlists", "flow"} {
		for name, mutate := range map[string]func(doc object){
			"missing":         func(doc object) { delete(doc, section) },
			"empty":           func(doc object) { doc[section] = "" },
			"only whitespace": func(doc object) { doc[section] = " \n\t" },
			"not text":        func(doc object) { doc[section] = object{} },
		} {
			t.Run(section+" "+name, func(t *testing.T) {
				doc := fixture(t, "design_record.json")
				mutate(doc)
				r, err := DecodeDesignRecord(encode(t, doc))
				if r != nil {
					t.Error("a design record came together with an error")
				}
				requireFaultAt(t, documentFaults(t, err, DesignRecordFormat), "/"+section)
			})
		}
	}
}

func TestDecodeDocumentsRefuse(t *testing.T) {
	threat := func(doc object) object { return doc["threats"].([]any)[0].(object) }
	cases := []struct {
		name    string
		fixture string
		mutate  func(doc object)
		path    string
	}{
		{"design record with an unknown section", "design_record.json", func(doc object) { doc["risks"] = "none" }, "/risks"},
		{"design record of another format", "design_record.json", func(doc object) { doc["format"] = ThreatModelFormat }, "/format"},
		{"design record without a format", "design_record.json", func(doc object) { delete(doc, "format") }, "/format"},
		{"threat model of another format", "threat_model.json", func(doc object) { doc["format"] = "cursus.threat-model/v2" }, "/format"},
		{"threat model without threats", "threat_model.json", func(doc object) { delete(doc, "threats") }, "/threats"},
		{"threat without concerns", "threat_model.json", func(doc object) { delete(threat(doc), "concerns") }, "/threats/0/concerns"},
		{"threat with no concern", "threat_model.json", func(doc object) { threat(doc)["concerns"] = []any{} }, "/threats/0/concerns"},
		{"threat without mitigations", "threat_model.json", func(doc object) { delete(threat(doc), "mitigations") }, "/threats/0/mitigations"},
		{"threat without references", "threat_model.json", func(doc object) { delete(threat(doc), "references") }, "/threats/0/references"},
		{"threat with an empty id", "threat_model.json", func(doc object) { threat(doc)["id"] = "" }, "/threats/0/id"},
		{"threat with an empty title", "threat_model.json", func(doc object) { threat(doc)["title"] = " " }, "/threats/0/title"},
		{"threat with an unknown field", "threat_model.json", func(doc object) { threat(doc)["severity"] = "high" }, "/threats/0/severity"},
		{"concern that is not text", "threat_model.json", func(doc object) { threat(doc)["concerns"] = []any{7} }, "/threats/0/concerns/0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := fixture(t, tc.fixture)
			tc.mutate(doc)
			var err error
			format := DesignRecordFormat
			if tc.fixture == "threat_model.json" {
				format = ThreatModelFormat
				_, err = DecodeThreatModel(encode(t, doc))
			} else {
				_, err = DecodeDesignRecord(encode(t, doc))
			}
			requireFaultAt(t, documentFaults(t, err, format), tc.path)
		})
	}
}

func TestDecodeDocumentsRefuseADuplicateKey(t *testing.T) {
	_, err := DecodeDesignRecord([]byte(`{"format":"cursus.design-record/v1","autonomy":"a","run_shape":"b","budgets":"c","allowlists":"d","flow":"e","flow":"f"}`))
	requireFaultAt(t, documentFaults(t, err, DesignRecordFormat), "/flow")

	_, err = DecodeThreatModel([]byte(`{"format":"cursus.threat-model/v1","threats":[],"threats":[]}`))
	requireFaultAt(t, documentFaults(t, err, ThreatModelFormat), "/threats")
}
