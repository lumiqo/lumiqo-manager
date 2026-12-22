package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitVersionSupported(t *testing.T) {
	for output, want := range map[string]bool{
		"git version 2.43.0\n":             false,
		"git version 2.53.9\n":             false,
		"git version 2.54.0\n":             true,
		"git version 2.56.1\n":             true,
		"git version 2.54.0.windows.1\n":   true,
		"git version 2.54.0-rc1\n":         true,
		"git version 3.0.0\n":              true,
		"git version 1.99.0\n":             false,
		"git version\n":                    false,
		"git version unknown\n":            false,
		"something else entirely 2.56.1\n": false,
	} {
		if got := gitVersionSupported(output); got != want {
			t.Errorf("gitVersionSupported(%q) = %v, want %v", output, got, want)
		}
	}
}

func TestGitSigningKey(t *testing.T) {
	gpg, err := exec.LookPath("gpg")
	if err != nil {
		t.Skip("gpg unavailable")
	}
	key := filepath.Join(t.TempDir(), "key.asc")
	if err := os.WriteFile(key, []byte(gitKey), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(gpg, "--no-options", "--homedir", t.TempDir(), "--batch", "--show-keys", "--with-colons", key).Output()
	if err != nil || strings.Count(string(out), "pub:") != 1 ||
		!strings.Contains(string(out), ":F911AB184317630C59970973E363C90F8F1B6217:") {
		t.Fatalf("unexpected signing key %q: %v", out, err)
	}
}
