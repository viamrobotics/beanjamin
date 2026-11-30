package order

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestIssueKindsMatchKioskContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "contracts", "issue_kinds.json"))
	if err != nil {
		t.Fatalf("reading contract: %v", err)
	}
	var want []struct {
		Key      string `json:"key"`
		Label    string `json:"label"`
		Severity string `json:"severity"`
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("decoding contract: %v", err)
	}
	got := make([]IssueKind, 0, len(want))
	for _, w := range want {
		got = append(got, IssueKind{Key: w.Key, Label: w.Label, Severity: w.Severity})
	}
	if !reflect.DeepEqual(IssueKinds, got) {
		t.Errorf("IssueKinds = %+v, want the kiosk contract %+v", IssueKinds, got)
	}
}
