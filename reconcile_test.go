package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReconcileComponentPolicy(t *testing.T) {
	components := []component{
		{name: "apt", policy: "required"},
		{name: "first", policy: "recommended"},
		{name: "removed", policy: "recommended"},
		{name: "damaged", policy: "recommended", present: true},
		{name: "healthy", policy: "recommended", present: true, ready: true},
		{name: "distribution", policy: "optional"},
	}
	history := installedComponents{"apt": true, "removed": true, "damaged": true, "distribution": true}
	for _, tc := range []struct {
		restore, distribution bool
		removed, optional     string
	}{
		{false, false, "skip_previously_installed", "skip_optional"},
		{true, false, "install", "skip_optional"},
		{false, true, "skip_previously_installed", "install"},
		{true, true, "install", "install"},
	} {
		components[5].selected = tc.distribution
		report := planComponents(components, history, tc.restore)
		var got []string
		for _, diff := range report.Components {
			got = append(got, diff.Action)
		}
		want := []string{"install", "install", tc.removed, "install", "none", tc.optional}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("restore=%v distribution=%v: actions %v, want %v", tc.restore, tc.distribution, got, want)
		}
	}
}

func TestReconcileUpdatesPreviouslyInstalledDistribution(t *testing.T) {
	distribution := component{name: "distribution", policy: "optional", present: true, currentVersion: "v1.9.0", targetVersion: "v1.10.0"}
	history := installedComponents{}
	report := planComponents([]component{distribution}, history, false)
	diff := report.Components[0]
	if diff.Action != "install" || diff.CurrentVersion != "v1.9.0" || diff.TargetVersion != "v1.10.0" {
		t.Fatalf("unexpected Distribution diff: %+v", diff)
	}
	distribution.currentVersion = distribution.targetVersion
	distribution.ready = true
	if got := planComponents([]component{distribution}, history, false).Components[0].Action; got != "none" {
		t.Fatalf("current Distribution action = %q", got)
	}
}

func TestReconcileRetriesFailureAndIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manager", "installed-components.json")
	attempts := map[string]int{}
	ready := map[string]bool{}
	fail := true
	apply := func() (reconcileReport, error) {
		return withComponentHistory(path, func(history installedComponents, save func() error) (reconcileReport, error) {
			var components []component
			for _, entry := range []struct{ name, policy string }{{"apt", "required"}, {"environment", "recommended"}} {
				components = append(components, component{
					name: entry.name, policy: entry.policy, present: ready[entry.name], ready: ready[entry.name],
					install: func() error {
						attempts[entry.name]++
						if entry.name == "environment" && fail {
							return errors.New("temporary provisioning failure")
						}
						ready[entry.name] = true
						return nil
					},
				})
			}
			return applyComponents(planComponents(components, history, false), components, history, save)
		})
	}
	if _, err := apply(); err == nil {
		t.Fatal("expected provisioning failure")
	}
	history, err := readInstalledComponents(path)
	if err != nil || !reflect.DeepEqual(history, installedComponents{"apt": true}) {
		t.Fatalf("history after failure = %v, err = %v", history, err)
	}

	fail = false
	report, err := apply()
	if err != nil || !reflect.DeepEqual(report.Applied, []string{"environment"}) {
		t.Fatalf("retry applied %v, err = %v", report.Applied, err)
	}
	report, err = apply()
	if err != nil || len(report.Applied) != 0 || attempts["apt"] != 1 || attempts["environment"] != 2 {
		t.Fatalf("third run applied %v, attempts = %v, err = %v", report.Applied, attempts, err)
	}
	history, err = readInstalledComponents(path)
	if err != nil || !reflect.DeepEqual(history, installedComponents{"apt": true, "environment": true}) {
		t.Fatalf("history after retry = %v, err = %v", history, err)
	}
}

func TestReconcileHistoryRejectsCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "installed-components.json")
	if err := os.WriteFile(path, []byte("null"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := withComponentHistory(path, func(installedComponents, func() error) (bool, error) {
		t.Fatal("apply called with invalid history")
		return false, nil
	}); err == nil {
		t.Fatal("expected corrupt history error")
	}
}

func TestReconcilePlanCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var stdout bytes.Buffer
	if err := run([]string{"reconcile", "--plan"}, nil, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	var report reconcileReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || len(report.Components) != 14 || len(report.Applied) != 0 {
		t.Fatalf("unexpected plan %q, err = %v", stdout.String(), err)
	}
	if diff := report.Components[1]; diff.Name != "gcloud" || diff.Policy != "required" || diff.Action != "install" {
		t.Fatalf("unexpected Google Cloud CLI in plan: %+v", diff)
	}
	if diff := report.Components[2]; diff.Name != "git" || diff.Policy != "required" {
		t.Fatalf("unexpected Git in plan: %+v", diff)
	}
	if diff := report.Components[3]; diff.Name != "hushlogin" || diff.Policy != "required" {
		t.Fatalf("unexpected login configuration in plan: %+v", diff)
	}
	if diff := report.Components[4]; diff.Name != "environment" || diff.Policy != "required" {
		t.Fatalf("Pi's runtime environment must be required: %+v", diff)
	}
	if diff := report.Components[7]; diff.Name != "local-bin-path" || diff.Policy != "required" {
		t.Fatalf("unexpected ~/.local/bin component in plan: %+v", diff)
	}
	if diff := report.Components[8]; diff.Name != "claude" || diff.Policy != "required" || diff.TargetVersion != claudeTargetVersion {
		t.Fatalf("unexpected Claude Code component in plan: %+v", diff)
	}
	if diff := report.Components[9]; diff.Name != "codex" || diff.Policy != "required" || diff.TargetVersion != codexTargetVersion {
		t.Fatalf("unexpected Codex component in plan: %+v", diff)
	}
	if diff := report.Components[10]; diff.Name != "pi" || diff.Policy != "required" || diff.TargetVersion != piTargetVersion {
		t.Fatalf("unexpected pi component in plan: %+v", diff)
	}
	if diff := report.Components[11]; diff.Name != "playwright" || diff.Policy != "required" || diff.TargetVersion != playwrightTargetVersion {
		t.Fatalf("unexpected Playwright component in plan: %+v", diff)
	}
	if diff := report.Components[6]; diff.Name != "hf" || diff.Policy != "required" {
		t.Fatalf("Hugging Face CLI must be required: %+v", diff)
	}
	// applyComponents follows plan order: Docker must be provisioned before
	// distribution installation starts the user manager and Worker.
	if report.Components[5].Name != "docker" || report.Components[6].Name != "hf" || report.Components[10].Name != "pi" || report.Components[12].Name != "distribution" {
		t.Fatalf("Docker must precede distribution installation: %+v", report.Components)
	}
	for _, args := range [][]string{{}, {"--plan", "--apply"}, {"--plan", "--restore"}, {"--restore"}} {
		if err := run(append([]string{"reconcile"}, args...), nil, io.Discard, io.Discard); err == nil {
			t.Errorf("accepted invalid options %v", args)
		}
	}
}

func TestReconcileEnvironmentOnlyPlanCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var stdout bytes.Buffer
	if err := run([]string{"reconcile", "--plan", "--environment-only"}, nil, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	var report reconcileReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || len(report.Components) != 13 {
		t.Fatalf("unexpected environment plan %q, err = %v", stdout.String(), err)
	}
	foundDocker := false
	foundNATS := false
	for _, diff := range report.Components {
		if diff.Name == distributionRepo || diff.Distribution != nil {
			t.Fatalf("environment-only plan includes distribution: %+v", diff)
		}
		if diff.Name == "nats" {
			foundNATS = diff.Policy == "required"
		}
		if diff.Name == "docker" {
			foundDocker = true
			if diff.Policy != "required" || diff.Action == "skip_optional" {
				t.Fatalf("Docker is not installed by default: %+v", diff)
			}
		}
	}
	if !foundDocker || !foundNATS {
		t.Fatal("required Docker or NATS missing from environment plan")
	}
}

func TestReconcileKeepsReadyComponentWhenUpdateFails(t *testing.T) {
	updated := false
	components := []component{
		{name: "gcloud", policy: "required", present: true, ready: true, action: "update",
			install: func() error { return errors.New("source unreachable") }},
		{name: "git", policy: "required", present: true, ready: true, action: "update",
			install: func() error { updated = true; return nil }},
	}
	history := installedComponents{}
	report, err := applyComponents(planComponents(components, history, false), components, history, func() error { return nil })
	if err != nil || !updated || !reflect.DeepEqual(report.Applied, []string{"git"}) || len(report.Components[0].Warnings) != 1 {
		t.Fatalf("report=%+v updated=%v err=%v", report, updated, err)
	}
}
