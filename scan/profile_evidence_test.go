package scan

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyModelEvidence(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.org/x\nrequire example.org/y v1.2.3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	inv := &Inventory{Files: []InvFile{{Path: "go.mod"}, {Path: "large.go"}}, skipped: map[string]bool{"large.go": true}}
	techs := []Technology{{Evidence: []string{
		"go.mod", "go.mod:2 require example.org/y", "go.mod:1 require example.org/y",
		"go.mod:3", "missing.go:1 hi", "repository uses Go", "large.go:1 x",
	}}}
	verifyModelEvidence(root, inv, techs)
	for i, want := range []string{"true", "true", "true", "null", "false", "null", "null"} {
		v := techs[0].EvidenceVerified[i]
		if (v == nil) != (want == "null") || v != nil && *v != (want == "true") {
			t.Errorf("%q: got %v, want %s", techs[0].Evidence[i], v, want)
		}
	}
}

func TestModelCitationRequiresTextAndToleratesLineDrift(t *testing.T) {
	root := t.TempDir()
	body := "module example.org/x\n\n// header\n\nrequire   example.org/y  v1.2.3\n"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	inv := &Inventory{Files: []InvFile{{Path: "go.mod"}}}
	techs := []Technology{{Evidence: []string{
		"go.mod:1", "go.mod:3 require example.org/y v1.2.3", "go.mod:1 require example.org/y",
		"go.mod:5 Require example.org/y",
	}}}
	verifyModelEvidence(root, inv, techs)
	for i, want := range []string{"null", "true", "true", "false"} {
		v := techs[0].EvidenceVerified[i]
		if (v == nil) != (want == "null") || v != nil && *v != (want == "true") {
			t.Errorf("%q: got %v, want %s", techs[0].Evidence[i], v, want)
		}
	}
	if drift := techs[0].EvidenceLineDrift; len(drift) != 4 || drift[0] || drift[1] || !drift[2] || drift[3] {
		t.Fatalf("line drift = %v", drift)
	}
}
