package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A fake `chronicle` that prints a summary whose unconfirmed share is 11/15
// (0.73) on every preset, so the script's limits can be checked alone.
func runSmoke(t *testing.T, limit string) error {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "proj", ".depbot"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "proj", ".depbot", "chronicle.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(dir, "chronicle")
	body := `#!/usr/bin/env bash
while [ $# -gt 0 ]; do case "$1" in --preset) p=$2; shift;; esac; shift; done
echo '{"preset":"'$p'","frames":1,"cards":1,"free":1,"arrows":1,"hidden":0,"budget":40,"signals":0,"arrow_signals":0,"quality":{"edges":15,"structural":4,"token_match":11,"asserted":0,"rejected":0,"derived":0}}'
`
	if err := os.WriteFile(fake, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"../../scripts/diagram-smoke.sh"}
	if limit != "" {
		args = append(args, "--max-unconfirmed", limit)
	}
	args = append(args, filepath.Join(dir, "proj"))
	cmd := exec.Command("bash", args...)
	cmd.Env = append(os.Environ(), "CHRONICLE="+fake)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	return err
}

func TestDiagramSmoke_PerPresetLimit(t *testing.T) {
	if err := runSmoke(t, "c1=0.74,c2=0.74,c3=0.74,api=0.74,services=0.74"); err != nil {
		t.Fatalf("at the measured value (rounded up) must pass: %v", err)
	}
	if err := runSmoke(t, "c1=0.74,c2=0.74,c3=0.72,api=0.74,services=0.74"); err == nil {
		t.Fatal("c3 limit below the measured share must fail")
	}
	if err := runSmoke(t, "0.74"); err != nil {
		t.Fatalf("a single number applies to all presets: %v", err)
	}
	if err := runSmoke(t, "0.50"); err == nil {
		t.Fatal("single limit below the measured share must fail")
	}
	if err := runSmoke(t, ""); err == nil {
		t.Fatal("default 0.20 must fail on 0.73")
	}
}
