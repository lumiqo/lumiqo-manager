package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestCodexLockedAsset(t *testing.T) {
	url, digest, target, err := codexAsset()
	if err != nil || url != codexReleaseSource+codexTargetVersion+"/codex-package-"+target+".tar.gz" || len(digest) != 64 {
		t.Fatal(url, digest, target, err)
	}
}

func TestInspectCodex(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs the fake as the service user")
	}
	home := t.TempDir()
	standalone := filepath.Join(home, ".codex/packages/standalone")
	link := filepath.Join(home, ".local/bin/codex")
	if c := inspectCodexAt(link, standalone, io.Discard); c.present || c.ready || len(c.conflicts) != 0 {
		t.Fatalf("missing Codex: %+v", c)
	}
	release := filepath.Join(standalone, "releases/1.0.0-x86_64-unknown-linux-musl")
	for _, dir := range []string{filepath.Join(release, "bin"), filepath.Dir(link)} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	// A dangling link of the standalone layout is repaired.
	if err := os.Symlink(filepath.Join(standalone, "current/bin/codex"), link); err != nil {
		t.Fatal(err)
	}
	if c := inspectCodexAt(link, standalone, io.Discard); !c.present || c.ready || c.action != "repair" || len(c.conflicts) != 0 {
		t.Fatalf("broken standalone Codex: %+v", c)
	}
	// Any working version is ready; Codex updates itself.
	if err := os.WriteFile(filepath.Join(release, "bin/codex"), []byte("#!/bin/sh\necho 'codex-cli 1.0.0'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(release, filepath.Join(standalone, "current")); err != nil {
		t.Fatal(err)
	}
	if c := inspectCodexAt(link, standalone, io.Discard); !c.ready || c.currentVersion != "1.0.0" || c.targetVersion != codexTargetVersion {
		t.Fatalf("working Codex: %+v", c)
	}
	// A broken program outside the standalone layout is never replaced.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if c := inspectCodexAt(link, standalone, io.Discard); c.ready || len(c.conflicts) != 1 {
		t.Fatalf("unmanaged Codex: %+v", c)
	}
}
