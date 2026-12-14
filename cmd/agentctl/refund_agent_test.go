package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// docs/lifecycle/design/README.md records these values from a real run, so a
// change here is made together with a new run of that account.
const (
	refundAgentDir          = "../../examples/refund-agent"
	refundAgentHash         = "sha256:bb97dc5bf7754e8f3682b75ec55df64df41b5ef0501cbfd61781cc24a75c8e42"
	refundAgentThreatModel  = "sha256:b079f93da7baf535195c63298b325a1b8a137ab07e40c0df1c9f5cf4c71fd9a0"
	refundAgentDesignRecord = "sha256:362dd47db1863c57b605507cd8fcb1214d61609ac6f1c8116c5cd0ce8585dccf"
)

func refundAgentJSON(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(refundAgentDir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	converted, err := yamlToJSON(data)
	if err != nil {
		t.Fatalf("yamlToJSON of %s: %v", name, err)
	}
	return converted
}

func TestTheFirstAgentIsAcceptedWithTheHashTheAccountRecords(t *testing.T) {
	a := newAPI(t)
	args := []string{
		"validate", "-f", filepath.Join(refundAgentDir, "agent.yaml"),
		"--threat-model", filepath.Join(refundAgentDir, "threat-model.yaml"),
		"--design-record", filepath.Join(refundAgentDir, "design-record.yaml"),
	}
	var stdout, stderr bytes.Buffer

	if code := run(args, clientEnv(a.url, a.author()), &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}

	want := "hash: " + refundAgentHash + "\n" +
		"leg private_data: tools lookup_order\n" +
		"leg untrusted_input: inputs run_input; tools fetch_page\n" +
		"leg outbound: tools send_email\n" +
		"documents checked: yes\n"
	if stdout.String() != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", stdout.String(), want)
	}
}

func TestTheDocumentsOfTheFirstAgentHaveTheDigestsTheAccountRecords(t *testing.T) {
	threatModel, err := spec.DecodeThreatModel(refundAgentJSON(t, "threat-model.yaml"))
	if err != nil {
		t.Fatalf("DecodeThreatModel: %v", err)
	}
	if got, err := threatModel.Digest(); err != nil || got != refundAgentThreatModel {
		t.Errorf("threat model digest = %q, %v; want %q", got, err, refundAgentThreatModel)
	}

	designRecord, err := spec.DecodeDesignRecord(refundAgentJSON(t, "design-record.yaml"))
	if err != nil {
		t.Fatalf("DecodeDesignRecord: %v", err)
	}
	if got, err := designRecord.Digest(); err != nil || got != refundAgentDesignRecord {
		t.Errorf("design record digest = %q, %v; want %q", got, err, refundAgentDesignRecord)
	}
}
