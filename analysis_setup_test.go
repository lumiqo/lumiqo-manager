package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnalysisSetupPreservesUserProject(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	inputs := filepath.Join(root, "seed")
	project := filepath.Join(root, "user-project")
	if err := os.MkdirAll(inputs, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, data string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(inputs, "pyproject.toml"), "initial manifest\n", 0600)
	write(filepath.Join(inputs, "uv.lock"), "initial lock\n", 0600)
	uv := filepath.Join(root, "uv")
	// Use a real isolated Python venv, without downloading Python or packages.
	write(uv, `#!/bin/bash
set -eu
[[ $* == "sync --project "*" --locked --managed-python --no-build" ]]
project=$3
printf 'sync\n' >> "$project/sync.log"
"$TEST_PYTHON" -m venv --without-pip "$project/.venv"
`, 0700)
	run := func() {
		t.Helper()
		cmd := exec.Command("bash", "setup-analysis.sh", uv, inputs, project, "3.13.18")
		cmd.Env = append(os.Environ(), "TEST_PYTHON="+python)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("setup failed: %s (%v)", output, err)
		}
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	run()
	if read(filepath.Join(project, "pyproject.toml")) != "initial manifest\n" || read(filepath.Join(project, "uv.lock")) != "initial lock\n" || read(filepath.Join(project, ".python-version")) != "3.13.18\n" {
		t.Fatal("initial project was not seeded")
	}
	write(filepath.Join(project, "pyproject.toml"), "user-added dependencies\n", 0600)
	write(filepath.Join(project, "uv.lock"), "user lock\n", 0600)
	write(filepath.Join(project, ".python-version"), "user-python\n", 0600)
	venvPython := filepath.Join(project, ".venv", "bin", "python")
	cmd := exec.Command(venvPython, "-c", "import pathlib,sysconfig; pathlib.Path(sysconfig.get_path('purelib'), 'user_library.py').write_text('value = 42\\n')")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("add user library: %s (%v)", output, err)
	}
	// A changed Manager seed must not overwrite a user's project or resync it.
	write(filepath.Join(inputs, "pyproject.toml"), "new Manager defaults\n", 0600)
	write(filepath.Join(inputs, "uv.lock"), "new Manager lock\n", 0600)
	run()
	if read(filepath.Join(project, "pyproject.toml")) != "user-added dependencies\n" || read(filepath.Join(project, "uv.lock")) != "user lock\n" || read(filepath.Join(project, ".python-version")) != "user-python\n" || read(filepath.Join(project, "sync.log")) != "sync\n" {
		t.Fatal("Manager update changed user configuration or resynced the venv")
	}
	if output, err := exec.Command(venvPython, "-c", "import user_library; assert user_library.value == 42").CombinedOutput(); err != nil {
		t.Fatalf("user-added library was not retained: %s (%v)", output, err)
	}
	if err := os.RemoveAll(filepath.Join(project, ".venv")); err != nil {
		t.Fatal(err)
	}
	run()
	if read(filepath.Join(project, "uv.lock")) != "user lock\n" || read(filepath.Join(project, ".python-version")) != "user-python\n" || read(filepath.Join(project, "sync.log")) != "sync\nsync\n" {
		t.Fatal("venv repair did not preserve user configuration")
	}
}

func TestAnalysisSetupDoesNotReplaceIncompleteProject(t *testing.T) {
	project := t.TempDir()
	path := filepath.Join(project, "uv.lock")
	if err := os.WriteFile(path, []byte("user lock"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "setup-analysis.sh", "/missing-uv", "/missing-seed", project, "3.13.18")
	output, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "Missing pyproject.toml") {
		t.Fatalf("unexpected result: %s (%v)", output, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "user lock" {
		t.Fatalf("existing lock was changed: %q (%v)", data, err)
	}
}
