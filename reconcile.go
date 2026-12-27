package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const componentHistoryPath = "/var/lib/lumiqo/manager/installed-components.json"
const hushLoginPath = "/home/lumiqo/.hushlogin"

type installedComponents map[string]bool

func installComponent(repo string, stdin io.Reader, stderr io.Writer) (reconcileReport, error) {
	if repo != distributionRepo && repo != "docker" && repo != "nats" {
		return reconcileReport{}, fmt.Errorf("unsupported component %q", repo)
	}
	if os.Geteuid() != 0 {
		return reconcileReport{}, errors.New("install requires root")
	}
	if repo == "docker" {
		return withComponentHistory(componentHistoryPath, func(history installedComponents, save func() error) (reconcileReport, error) {
			components := []component{inspectDocker(true, stdin, stderr)}
			return applyComponents(planComponents(components, history, false), components, history, save)
		})
	}
	if repo == "nats" {
		return withComponentHistory(componentHistoryPath, func(history installedComponents, save func() error) (reconcileReport, error) {
			components := []component{inspectNATS(true, stderr)}
			return applyComponents(planComponents(components, history, false), components, history, save)
		})
	}
	return reconcile(true, false, false, repo, stdin, stderr)
}

type component struct {
	name, policy                  string
	selected                      bool
	currentVersion, targetVersion string
	present, ready                bool
	missingPackages               []string
	conflicts, warnings           []string
	refresh                       func() component
	install                       func() error
	action                        string
	distribution                  *distributionReport
	docker                        *dockerReport
}

type componentDifference struct {
	Name                string              `json:"name"`
	Policy              string              `json:"policy"`
	Present             bool                `json:"present"`
	Ready               bool                `json:"ready"`
	PreviouslyInstalled bool                `json:"previously_installed"`
	Action              string              `json:"action"`
	Conflicts           []string            `json:"conflicts,omitempty"`
	Warnings            []string            `json:"warnings,omitempty"`
	MissingPackages     []string            `json:"missing_packages,omitempty"`
	CurrentVersion      string              `json:"current_version,omitempty"`
	TargetVersion       string              `json:"target_version,omitempty"`
	Distribution        *distributionReport `json:"distribution,omitempty"`
	Docker              *dockerReport       `json:"docker,omitempty"`
}

type reconcileReport struct {
	Restore    bool                  `json:"restore"`
	Components []componentDifference `json:"components"`
	Applied    []string              `json:"applied"`
}

func reconcile(apply, restore, environmentOnly bool, repo string, stdin io.Reader, stderr io.Writer) (reconcileReport, error) {
	run := func(history installedComponents, save func() error) (reconcileReport, error) {
		aptMissing := missingPackages()
		aptReady := len(aptMissing) == 0 && githubCLIReady()
		gcloudMissing := missingAptPackages([]string{googleCloudCLIPackage})
		gcloudReady := len(gcloudMissing) == 0 && googleCloudCLIConfigured()
		gcloudAction := "install"
		if gcloudReady {
			gcloudAction = "update"
		} else if len(gcloudMissing) == 0 {
			gcloudAction = "repair"
		}
		gitPresent, gitAction := len(missingAptPackages([]string{"git"})) == 0, "install"
		gitIsReady := gitReady()
		if gitIsReady {
			gitAction = "update"
		}
		_, envErr := os.Stat(environmentRoot + "/current")
		envReady := managedEnvironmentReady()
		hushLogin, hushErr := os.Stat(hushLoginPath)
		components := []component{
			{name: "apt", policy: "required", present: len(aptMissing) == 0, ready: aptReady, missingPackages: aptMissing, install: func() error {
				_, err := setupHostAPT(true, stdin, stderr)
				return err
			}},
			{name: "gcloud", policy: "required", present: len(gcloudMissing) == 0, ready: gcloudReady, action: gcloudAction, missingPackages: gcloudMissing, install: func() error {
				return installGoogleCloudCLI(stdin, stderr)
			}},
			{name: "git", policy: "required", present: gitPresent, ready: gitIsReady, action: gitAction, install: func() error {
				return installGit(stdin, stderr)
			}},
			{name: "hushlogin", policy: "required", present: hushErr == nil, ready: hushErr == nil && hushLogin.Mode().IsRegular(), install: func() error {
				cmd := exec.Command("/usr/sbin/runuser", "-u", "lumiqo", "--", "/bin/sh", "-ec",
					`[ -f "$1" ] || (set -C; : > "$1")`, "sh", hushLoginPath)
				cmd.Stderr = stderr
				return cmd.Run()
			}},
			{name: "environment", policy: "required", present: envErr == nil || envReady, ready: envReady, install: func() error {
				return provisionEnvironment(stderr)
			}},
		}
		// Provision Docker and group membership before distribution installation
		// can start the user manager and Worker for the first time.
		components = append(components, inspectDocker(false, stdin, stderr))
		components = append(components, inspectHF(stderr))
		// ~/.local/bin holds Claude Code, Codex and the Lumiqot helpers; put
		// it on PATH before the first login and before Worker starts.
		components = append(components, inspectLocalBin(stderr), inspectClaude(stderr), inspectCodex(stderr))
		pi := inspectPi(stderr)
		// Check pi again against the runtime actually selected by apply.
		pi.refresh = func() component {
			current := inspectPi(stderr)
			for _, warning := range current.warnings {
				fmt.Fprintln(stderr, "pi:", warning)
			}
			return current
		}
		components = append(components, pi)
		playwright := inspectPlaywright(stderr)
		// Check Playwright again against the runtime actually selected by apply.
		playwright.refresh = func() component { return inspectPlaywright(stderr) }
		components = append(components, playwright)
		if !environmentOnly {
			c, err := inspectDistribution(repo == distributionRepo, apply)
			if err != nil {
				if !apply {
					return reconcileReport{}, err
				}
				c.selected = true
				c.install = func() error { return err }
			}
			components = append(components, c)
		}
		components = append(components, inspectNATS(apply, stderr))
		report := planComponents(components, history, restore)
		if !apply {
			return report, nil
		}
		return applyComponents(report, components, history, save)
	}
	if !apply {
		history, err := readInstalledComponents(componentHistoryPath)
		if err != nil {
			return reconcileReport{}, err
		}
		return run(history, nil)
	}
	return withComponentHistory(componentHistoryPath, run)
}

func planComponents(components []component, history installedComponents, restore bool) reconcileReport {
	report := reconcileReport{Restore: restore, Components: make([]componentDifference, 0, len(components)), Applied: []string{}}
	for _, c := range components {
		action := "none"
		switch {
		case len(c.conflicts) > 0:
			action = "blocked"
		case c.ready && c.action == "":
		case c.policy == "optional" && !c.present && !c.selected:
			action = "skip_optional"
		case c.policy == "recommended" && !c.present && history[c.name] && !restore:
			action = "skip_previously_installed"
		case c.action != "":
			action = c.action
		default:
			action = "install"
		}
		report.Components = append(report.Components, componentDifference{
			Name: c.name, Policy: c.policy, Present: c.present, Ready: c.ready,
			PreviouslyInstalled: history[c.name], Action: action, MissingPackages: c.missingPackages,
			Conflicts: c.conflicts, Warnings: c.warnings, CurrentVersion: c.currentVersion, TargetVersion: c.targetVersion, Distribution: c.distribution, Docker: c.docker,
		})
	}
	return report
}

func applyComponents(report reconcileReport, components []component, history installedComponents, save func() error) (reconcileReport, error) {
	for i, c := range components {
		if c.refresh != nil {
			c = c.refresh()
			report.Components[i] = planComponents([]component{c}, history, report.Restore).Components[0]
		}
		switch report.Components[i].Action {
		case "blocked":
			detail := strings.Join(c.conflicts, "; ")
			if detail == "" {
				detail = "blocked"
			}
			return report, fmt.Errorf("reconcile %s: %s", c.name, detail)
		case "install", "repair", "update", "recover":
			if err := c.install(); err != nil {
				if c.ready {
					// A failed update leaves a working component in place and
					// must not block the other components.
					warning := fmt.Sprintf("update failed, keeping the installed version: %v", err)
					fmt.Fprintf(os.Stderr, "warning: %s: %s\n", c.name, warning)
					report.Components[i].Warnings = append(report.Components[i].Warnings, warning)
					break
				}
				return report, fmt.Errorf("reconcile %s: %w", c.name, err)
			}
			report.Applied = append(report.Applied, c.name)
			if report.Components[i].Action == "recover" && c.distribution.Pending.Old == "" && !history[c.name] {
				continue
			}
		case "verify":
			if err := c.install(); err != nil {
				return report, fmt.Errorf("verify %s: %w", c.name, err)
			}
		case "none":
		default:
			continue
		}
		if err := recordComponent(history, save, c.name); err != nil {
			return report, err
		}
	}
	return report, nil
}

func recordComponent(history installedComponents, save func() error, name string) error {
	if history[name] {
		return nil
	}
	history[name] = true
	if err := save(); err != nil {
		delete(history, name)
		return fmt.Errorf("record %s installation: %w", name, err)
	}
	return nil
}

func withComponentHistory[T any](path string, run func(installedComponents, func() error) (T, error)) (T, error) {
	var zero T
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return zero, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, ".reconcile.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return zero, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return zero, err
	}
	history, err := readInstalledComponents(path)
	if err != nil {
		return zero, err
	}
	return run(history, func() error { return writeInstalledComponents(path, history) })
}

func readInstalledComponents(path string) (installedComponents, error) {
	history := installedComponents{}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return history, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &history); err != nil || history == nil {
		return nil, fmt.Errorf("invalid installation history at %s", path)
	}
	return history, nil
}

func writeInstalledComponents(path string, history installedComponents) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	file, err := os.CreateTemp(dir.Name(), ".installed-components-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(history)
	if err := errors.Join(writeErr, file.Chmod(0644), file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return dir.Sync()
}
