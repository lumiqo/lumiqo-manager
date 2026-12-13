package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const playwrightRoot = "/opt/lumiqo/playwright"
const playwrightLink = "/usr/local/bin/playwright"

// playwrightNodeFolder is where the managed Node.js runtime's <prefix>/lib/node
// global folder points, so require("playwright") resolves from any directory.
const playwrightNodeFolder = playwrightRoot + "/current/lib/node"

//go:embed install-playwright.sh
var playwrightInstaller string

//go:embed playwright/package.json
var playwrightProject string

//go:embed playwright/package-lock.json
var playwrightLock string

var playwrightTargetVersion = lockedVersion("playwright")

func playwrightRevision() string {
	revision := sha256.Sum256([]byte(playwrightInstaller + playwrightProject + playwrightLock + lockInputs("playwright")))
	return fmt.Sprintf("%x", revision[:12])
}

// Read metadata from the selected release, even when the public link is missing.
func playwrightRelease(root string) (release, version, revision string) {
	target, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil || filepath.Dir(target) != "versions" || target != filepath.Clean(target) {
		return "", "", ""
	}
	release = filepath.Join(root, target)
	if _, err := os.Stat(filepath.Join(release, ".complete")); err != nil {
		return "", "", ""
	}
	data, err := os.ReadFile(filepath.Join(release, "package.json"))
	if err != nil {
		return "", "", ""
	}
	var project struct{ Dependencies map[string]string }
	if json.Unmarshal(data, &project) != nil {
		return "", "", ""
	}
	revision, _, _ = strings.Cut(filepath.Base(release), "-")
	return release, project.Dependencies["playwright"], revision
}

func playwrightCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/bin/bash", append([]string{"-s", "--"}, args...)...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8"}
	cmd.Stdin = strings.NewReader(playwrightInstaller)
	return cmd
}

func playwrightCheck(release, version string) bool {
	if release == "" || version == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
	defer cancel()
	return playwrightCommand(ctx, "--check", release, version, piServiceUser).Run() == nil
}

func inspectPlaywright(stderr io.Writer) component {
	return inspectPlaywrightAt(playwrightRoot, playwrightLink, environmentBin, stderr)
}

func inspectPlaywrightAt(root, destination, runtimeBin string, stderr io.Writer) component {
	target := filepath.Join(root, "current/bin/playwright")
	link, _ := os.Readlink(destination)
	var conflicts []string
	if _, err := os.Lstat(destination); link != target && !errors.Is(err, os.ErrNotExist) {
		conflicts = append(conflicts, "move the unmanaged entry at "+destination+" aside and retry")
	}
	release, version, revision := playwrightRelease(root)
	_, currentErr := os.Lstat(filepath.Join(root, "current"))
	c := component{name: "playwright", policy: "required", present: currentErr == nil,
		currentVersion: version, targetVersion: playwrightTargetVersion, conflicts: conflicts}
	healthy := len(conflicts) == 0 && revision == playwrightRevision() && version == playwrightTargetVersion &&
		playwrightCheck(release, version)
	switch {
	case healthy:
		if link == target {
			c.ready = true
		} else {
			c.action = "repair"
		}
	case revision != "" && revision != playwrightRevision():
		c.action = "update"
	case c.present:
		c.action = "repair"
	}
	c.install = func() error {
		// Restore a missing link to a healthy release without rebuilding it.
		if healthy && link == "" {
			return os.Symlink(target, destination)
		}
		return installPlaywright(root, destination, runtimeBin, stderr)
	}
	return c
}

func playwrightStatus() componentDifference {
	return planComponents([]component{inspectPlaywright(io.Discard)}, nil, false).Components[0]
}

func installPlaywright(root, destination, runtimeBin string, stderr io.Writer) error {
	inputs, err := os.MkdirTemp("", "lumiqo-playwright-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(inputs)
	for name, data := range map[string]string{"package.json": playwrightProject, "package-lock.json": playwrightLock} {
		if err := os.WriteFile(filepath.Join(inputs, name), []byte(data), 0600); err != nil {
			return err
		}
	}
	cmd := playwrightCommand(context.Background(), root, inputs, playwrightRevision(), destination, runtimeBin,
		playwrightTargetVersion, piServiceUser)
	cmd.Stdout, cmd.Stderr = stderr, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("provision Playwright: %w", err)
	}
	return nil
}
