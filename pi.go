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
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const piRoot = "/opt/lumiqo/pi"
const piLink = "/usr/local/bin/pi"
const piServiceUser = "lumiqo"
const piServiceBin = "/home/lumiqo/.local/bin"

//go:embed install-pi.sh
var piInstaller string

//go:embed pi/package.json
var piProject string

//go:embed pi/package-lock.json
var piLock string

// piModels is the default Pi model catalog. The installer places it only when
// the Pi user has no models.json yet and never replaces an existing one.
//
//go:embed pi/models.json
var piModels string

var piTargetVersion = lockedVersion("pi")

func piPackageVersion(data []byte) string {
	var project struct {
		Dependencies map[string]string
	}
	if json.Unmarshal(data, &project) != nil {
		return ""
	}
	return project.Dependencies["@earendil-works/pi-coding-agent"]
}

func piRevision() string {
	revision := sha256.Sum256([]byte(piInstaller + piProject + piLock + piModels + lockInputs("pi")))
	return fmt.Sprintf("%x", revision[:12])
}

func piPaths(root, link, path, serviceBin string) (conflicts, warnings []string) {
	target := filepath.Join(root, "current/bin/pi")
	dest, _ := os.Readlink(link)
	if _, err := os.Lstat(link); dest != target && !errors.Is(err, os.ErrNotExist) {
		conflicts = append(conflicts, "move the unmanaged entry at "+link+" aside and retry")
	}
	dirs := append([]string{serviceBin}, filepath.SplitList(path)...)
	for _, dir := range dirs {
		candidate, err := filepath.Abs(filepath.Join(dir, "pi"))
		if err != nil || candidate == link {
			continue
		}
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			continue
		}
		if alias, err := filepath.EvalSymlinks(candidate); err == nil {
			if managed, err := filepath.EvalSymlinks(link); err == nil && managed == alias && len(conflicts) == 0 {
				continue
			}
		}
		warning := candidate + " can shadow managed pi; use " + link + " explicitly or adjust PATH"
		if !slices.Contains(warnings, warning) {
			warnings = append(warnings, warning)
		}
	}
	return conflicts, warnings
}

// Read metadata from the selected release, even when the public link is missing.
func piRelease(root string) (entry, version, revision string) {
	target, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil || filepath.Dir(target) != "versions" || target != filepath.Clean(target) {
		return "", "", ""
	}
	release := filepath.Join(root, target)
	if _, err := os.Stat(filepath.Join(release, ".complete")); err != nil {
		return "", "", ""
	}
	data, err := os.ReadFile(filepath.Join(release, "package.json"))
	if err != nil {
		return "", "", ""
	}
	revision, _, _ = strings.Cut(filepath.Base(release), "-")
	return filepath.Join(release, "bin/pi"), piPackageVersion(data), revision
}

func piCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/bin/bash", append([]string{"-s", "--"}, args...)...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8"}
	cmd.Stdin = strings.NewReader(piInstaller)
	return cmd
}

func piSmoke(entry, version string) bool {
	if entry == "" || version == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	return piCommand(ctx, "--check", entry, version, piServiceUser).Run() == nil
}

func inspectPi(stderr io.Writer) component {
	return inspectPiAt(piRoot, piLink, environmentBin, stderr)
}

func inspectPiAt(root, destination, runtimeBin string, stderr io.Writer) component {
	conflicts, warnings := piPaths(root, destination, os.Getenv("PATH"), piServiceBin)
	entry, version, revision := piRelease(root)
	_, currentErr := os.Lstat(filepath.Join(root, "current"))
	link, _ := os.Readlink(destination)
	target := filepath.Join(root, "current/bin/pi")
	c := component{name: "pi", policy: "required", present: currentErr == nil,
		currentVersion: version, targetVersion: piTargetVersion, conflicts: conflicts, warnings: warnings}
	healthy := len(conflicts) == 0 && revision == piRevision() && version == piTargetVersion && piSmoke(entry, version)
	switch {
	case healthy:
		if link == target {
			c.ready = true
		} else {
			c.action = "repair"
		}
	case revision != "" && revision != piRevision():
		c.action = "update"
	case c.present:
		c.action = "repair"
	}
	c.install = func() error {
		// Restore a missing link to a healthy release without rebuilding it.
		if healthy && link == "" {
			return os.Symlink(target, destination)
		}
		return installPi(root, destination, runtimeBin, stderr)
	}
	return c
}

func piStatus() componentDifference {
	return planComponents([]component{inspectPi(io.Discard)}, nil, false).Components[0]
}

// piAgentDir is the Pi state directory that receives the default models.json.
// Root installs target the service user; other callers use their own Pi state.
func piAgentDir() (string, error) {
	if os.Geteuid() == 0 {
		account, err := user.Lookup(piServiceUser)
		if err != nil {
			return "", err
		}
		return filepath.Join(account.HomeDir, ".pi", "agent"), nil
	}
	if dir := os.Getenv("PI_CODING_AGENT_DIR"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".pi", "agent"), nil
}

func installPi(root, destination, runtimeBin string, stderr io.Writer) error {
	agentDir, err := piAgentDir()
	if err != nil {
		return err
	}
	inputs, err := os.MkdirTemp("", "lumiqo-pi-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(inputs)
	for name, data := range map[string]string{"package.json": piProject, "package-lock.json": piLock, "models.json": piModels} {
		if err := os.WriteFile(filepath.Join(inputs, name), []byte(data), 0600); err != nil {
			return err
		}
	}
	cmd := piCommand(context.Background(), root, inputs, piRevision(), destination, runtimeBin, piTargetVersion, piServiceUser, agentDir)
	cmd.Stdout, cmd.Stderr = stderr, stderr
	return cmd.Run()
}

func piAuthState(provider string) string {
	path, err := exec.LookPath("pi")
	if err != nil {
		return "missing"
	}
	// A provider-specific check can resolve user-configured credentials. Keep
	// it opt-in, run it as the caller, and discard everything except the status.
	if provider == "" || os.Geteuid() == 0 {
		return "unverified"
	}
	actual, err := filepath.EvalSymlinks(path)
	want, _ := filepath.EvalSymlinks(piLink)
	target, _ := os.Readlink(piLink)
	if err != nil || actual != want || target != piRoot+"/current/bin/pi" {
		return "unverified"
	}
	output, err := probe(piLink, "auth", "check", "--no-refresh", "--provider", provider)
	if err == nil && strings.TrimSpace(string(output)) == "ready" {
		return "ready"
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && strings.TrimSpace(string(output)) == "not_ready" {
		return "not_ready"
	}
	return "unverified"
}

func piLogin(provider string, stdin io.Reader, stdout, stderr io.Writer) error {
	if os.Geteuid() == 0 {
		return errors.New("run auth --login pi as the user who will use pi, without sudo")
	}
	if provider != "" {
		return interactive(stdin, stdout, stderr, "pi", "auth", "login", provider)
	}
	fmt.Fprintln(stderr, "Enter /login in pi and select a provider, then exit pi when finished.")
	return interactive(stdin, stdout, stderr, "pi", "--no-session")
}
