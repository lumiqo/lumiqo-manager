package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvironmentFailurePreservesCurrent(t *testing.T) {
	for _, scenario := range []string{"newer-installed", "invalid-lock", "download-error"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			old := filepath.Join(root, "versions", "old")
			bin := filepath.Join(old, "bin")
			if err := os.MkdirAll(bin, 0755); err != nil {
				t.Fatal(err)
			}
			write := func(path, content string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), mode); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(old, ".manager-revision"), "test-revision\n", 0644)
			write(filepath.Join(old, ".complete"), "", 0644)
			inputs := t.TempDir()
			lock := environmentVersions
			if scenario == "invalid-lock" {
				lock = "{}"
			}
			write(filepath.Join(inputs, "versions.json"), lock, 0644)
			if scenario == "newer-installed" {
				write(filepath.Join(old, ".runtime-versions"), "node=24.999.0\n", 0644)
			}
			write(filepath.Join(bin, "curl"), "#!/bin/sh\necho download-failed >&2\nexit 42\n", 0755)
			if err := os.Symlink("versions/old", filepath.Join(root, "current")); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "install-environment.sh", root, inputs, "test-revision", "amd64", playwrightNodeFolder)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected failure, got %s", output)
			}
			want := map[string]string{"download-error": "download-failed", "newer-installed": "Preserving installed node", "invalid-lock": ""}[scenario]
			if !strings.Contains(string(output), want) {
				t.Fatalf("expected %q in failure: %s", want, output)
			}
			current, err := os.Readlink(filepath.Join(root, "current"))
			if err != nil || current != "versions/old" {
				t.Fatalf("current changed: %q, %v", current, err)
			}
			if _, err := os.Stat(filepath.Join(old, ".complete")); err != nil {
				t.Fatalf("previous payload was damaged: %v", err)
			}
			entries, err := os.ReadDir(filepath.Join(root, "versions"))
			if err != nil || len(entries) != 1 || entries[0].Name() != "old" {
				t.Fatalf("incomplete payload was not cleaned up: %v, %v", entries, err)
			}
		})
	}
}
