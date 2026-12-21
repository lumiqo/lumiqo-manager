package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeLockedAsset(t *testing.T) {
	url, digest, err := claudeAsset()
	if err != nil || !strings.HasPrefix(url, claudeReleaseSource+claudeTargetVersion+"/linux-") || len(digest) != 64 {
		t.Fatal(url, digest, err)
	}
}

func TestInspectClaude(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs the fake as the service user")
	}
	home := t.TempDir()
	versions := filepath.Join(home, ".local/share/claude/versions")
	link := filepath.Join(home, ".local/bin/claude")
	if c := inspectClaudeAt(link, versions, io.Discard); c.present || c.ready || len(c.conflicts) != 0 {
		t.Fatalf("missing Claude: %+v", c)
	}
	if err := os.MkdirAll(versions, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		t.Fatal(err)
	}
	// A dangling link of the native layout is repaired.
	if err := os.Symlink(filepath.Join(versions, "1.0.0"), link); err != nil {
		t.Fatal(err)
	}
	if c := inspectClaudeAt(link, versions, io.Discard); !c.present || c.ready || c.action != "repair" || len(c.conflicts) != 0 {
		t.Fatalf("broken native Claude: %+v", c)
	}
	// Any working version is ready; Claude Code updates itself.
	if err := os.WriteFile(filepath.Join(versions, "1.0.0"), []byte("#!/bin/sh\necho '1.0.0 (Claude Code)'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if c := inspectClaudeAt(link, versions, io.Discard); !c.ready || c.currentVersion != "1.0.0" || c.targetVersion != claudeTargetVersion {
		t.Fatalf("working Claude: %+v", c)
	}
	// A broken program that is not in the native layout is never replaced.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if c := inspectClaudeAt(link, versions, io.Discard); c.ready || len(c.conflicts) != 1 {
		t.Fatalf("unmanaged Claude: %+v", c)
	}
}

func TestLocalBinPath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("edits files as the service user")
	}
	home := t.TempDir()
	dir := filepath.Join(home, ".local/bin")
	bashrc := filepath.Join(home, ".bashrc")
	profile := filepath.Join(home, ".profile")
	original := "# ~/.bashrc\ncase $- in\n    *i*) ;;\n      *) return;;\nesac\n"
	if err := os.WriteFile(bashrc, []byte(original), 0640); err != nil {
		t.Fatal(err)
	}
	c := inspectLocalBinAt(home, io.Discard)
	if c.present || c.ready {
		t.Fatalf("fresh home: %+v", c)
	}
	for range 2 {
		if err := c.install(); err != nil {
			t.Fatal(err)
		}
	}
	if c := inspectLocalBinAt(home, io.Discard); !c.present || !c.ready {
		t.Fatalf("after install: %+v", c)
	}
	envFile := filepath.Join(home, ".config/environment.d/99-lumiqo-manager.conf")
	if data, err := os.ReadFile(envFile); err != nil || string(data) != "PATH=${HOME}/.local/bin:${PATH}\n" {
		t.Fatalf("environment.d = %q, %v", data, err)
	}
	if err := os.Remove(envFile); err != nil {
		t.Fatal(err)
	}
	if inspectLocalBinAt(home, io.Discard).ready {
		t.Fatal("missing environment.d file reported ready")
	}
	data, _ := os.ReadFile(bashrc)
	if !strings.HasPrefix(string(data), localBinBlock) || !strings.HasSuffix(string(data), original) || strings.Count(string(data), localBinBegin) != 1 {
		t.Fatalf(".bashrc = %q", data)
	}
	if info, _ := os.Stat(bashrc); info.Mode().Perm() != 0640 {
		t.Fatalf(".bashrc mode %v", info.Mode())
	}
	if data, _ := os.ReadFile(profile); string(data) != localBinBlock {
		t.Fatalf(".profile = %q", data)
	}
	if info, _ := os.Stat(profile); info.Mode().Perm() != 0644 {
		t.Fatalf(".profile mode %v", info.Mode())
	}
	// The block adds ~/.local/bin to PATH once, also in a non-interactive shell.
	out, err := asServiceUser("/usr/bin/env", "HOME="+home, "/bin/bash", "-c", `PATH=/usr/bin:/bin; . "$1"; . "$1"; printf %s "$PATH"`, "sh", bashrc).Output()
	if err != nil || string(out) != dir+":/usr/bin:/bin" {
		t.Fatalf("PATH = %q, %v", out, err)
	}
}
