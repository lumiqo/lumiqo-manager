package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRuntimeVersionSelection(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatal("jq is required to test runtime version selection")
	}
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-7 * 24 * time.Hour).Unix()
	for _, tc := range []struct {
		name, major, metadata, want string
	}{
		{"seven day boundary", "24", `[
            {"version":"24.9.0","created_at":"2026-11-01T00:00:00Z"},
            {"version":"24.10.0","created_at":"2026-11-19T12:00:00.0Z"},
            {"version":"24.10.1","created_at":"2026-11-19T12:00:00.001Z"},
            {"version":"24.11.0","created_at":"2026-11-19T12:00:01Z"},
            {"version":"24.12.0","created_at":"2026-11-25T00:00:00Z"},
            {"version":"24.13.0","created_at":"2026-11-27T00:00:00Z"},
            {"version":"25.0.0","created_at":"2026-10-01T00:00:00Z"}
        ]`, "24.10.0"},
		{"exclude undated malformed and prerelease", "24", `[
            {"version":"24.1.0","created_at":"2026-10-01T00:00:00Z"},
            {"version":"24.2.0"},
            {"version":"24.3.0","created_at":"bad-date"},
            {"version":"24.4.0","created_at":"2026-10-01T00:00:00Z","prerelease":true},
            {"version":"24.5.0-rc.1","created_at":"2026-10-01T00:00:00Z"}
        ]`, "24.1.0"},
		{"go minor updates and numeric ordering", "1", `[
            {"version":"1.9.9","created_at":"2026-10-01T00:00:00Z"},
            {"version":"1.27.3","created_at":"2026-10-01T00:00:00Z"},
            {"version":"1.27.10","created_at":"2026-10-01T00:00:00Z"},
            {"version":"1.28rc1","created_at":"2026-10-01T00:00:00Z"},
            {"version":"2.0.0","created_at":"2026-10-01T00:00:00Z"}
        ]`, "1.27.10"},
		{"no eligible release", "24", `[{"version":"24.0.0","created_at":"2026-11-20T00:00:00Z"}]`, ""},
		{"empty list", "1", `[]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("jq", "-er", "--arg", "major", tc.major, "--argjson", "cutoff", fmt.Sprint(cutoff), "-f", "runtime-version.jq")
			cmd.Stdin = strings.NewReader(tc.metadata)
			output, err := cmd.Output()
			if tc.want == "" {
				if err == nil {
					t.Fatalf("expected failure, got %q", output)
				}
				return
			}
			if err != nil || strings.TrimSpace(string(output)) != tc.want {
				t.Fatalf("got %q, %v; want %s", output, err, tc.want)
			}
		})
	}
}

func TestEnvironmentFailurePreservesCurrent(t *testing.T) {
	for _, scenario := range []string{"fetch-error", "undated", "empty-output", "download-error"} {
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
			write(filepath.Join(old, ".runtime-versions"), "previous versions\n", 0644)
			write(filepath.Join(bin, "mise"), `#!/bin/bash
case "$MISE_TEST_SCENARIO" in
    undated) printf '[{"version":"24.0.0"}]';;
    empty-output) exit 0;;
    *)
        if [[ $2 == node ]]; then version=24.0.0; else version=1.27.0; fi
        printf '[{"version":"%s","created_at":"2020-01-01T00:00:00Z"}]' "$version"
        if [[ $MISE_TEST_SCENARIO == fetch-error ]]; then exit 42; fi
        ;;
esac
`, 0755)
			// Prevent network access; download-error reaches this after resolution.
			write(filepath.Join(bin, "curl"), "#!/bin/sh\necho download-failed >&2\nexit 42\n", 0755)
			if err := os.Symlink("versions/old", filepath.Join(root, "current")); err != nil {
				t.Fatal(err)
			}
			inputs, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "install-environment.sh", root, inputs, "test-revision", "amd64", analysisSmoke)
			cmd.Env = append(os.Environ(), "MISE_TEST_SCENARIO="+scenario, "PATH="+bin+":"+os.Getenv("PATH"))
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected failure, got %s", output)
			}
			if scenario == "download-error" && !strings.Contains(string(output), "download-failed") {
				t.Fatalf("did not reach payload download: %s", output)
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

func TestHealthyEnvironmentChecksForRuntimeUpdates(t *testing.T) {
	c := component{name: "environment", policy: "recommended", present: true, ready: true, action: environmentAction(true)}
	report := planComponents([]component{c}, installedComponents{"environment": true}, false)
	if report.Components[0].Action != "update" {
		t.Fatalf("healthy environment must check for updates: %+v", report)
	}
}
