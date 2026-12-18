package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestExportContractsCLI(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer

	if err := run([]string{"--out", dir}, &stdout, &stderr); err != nil {
		t.Fatalf("export CLI failed: %v (stderr=%s)", err, stderr.String())
	}
	stdout.Reset()
	if err := run([]string{"--out", dir, "--check"}, &stdout, &stderr); err != nil {
		t.Fatalf("check CLI failed after fresh export: %v", err)
	}

	target := filepath.Join(dir, "openapi.json")
	if err := os.WriteFile(target, []byte(`{"tampered":true}`+"\n"), 0o644); err != nil {
		t.Fatalf("WriteFile tamper: %v", err)
	}
	if err := run([]string{"--out", dir, "--check"}, &stdout, &stderr); err == nil {
		t.Fatal("check CLI passed despite tampered openapi.json")
	}

	repoContractsDir := filepath.Join("..", "..", "contracts", "api-v1")
	if _, err := os.Stat(repoContractsDir); err == nil {
		stdout.Reset()
		if err := run([]string{"--out", repoContractsDir, "--check"}, &stdout, &stderr); err != nil {
			t.Fatalf("repo contracts/api-v1 drift: %v", err)
		}
	}
}
