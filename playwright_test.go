package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPlaywrightLockMatchesPin(t *testing.T) {
	var lock struct {
		Packages map[string]struct {
			Version, Resolved, Integrity string
		}
	}
	if err := json.Unmarshal([]byte(playwrightLock), &lock); err != nil {
		t.Fatal(err)
	}
	var entry struct{ Artifact, Integrity string }
	if err := json.Unmarshal(managedVersionLock["playwright"], &entry); err != nil {
		t.Fatal(err)
	}
	pkg := lock.Packages["node_modules/playwright"]
	if pkg.Version != playwrightTargetVersion || pkg.Resolved != entry.Artifact || pkg.Integrity != entry.Integrity {
		t.Fatalf("playwright lock %+v does not match pin %q %+v", pkg, playwrightTargetVersion, entry)
	}
	// playwright requires the exact playwright-core build, which pins the browsers.
	if core := lock.Packages["node_modules/playwright-core"]; core.Version != playwrightTargetVersion || core.Integrity == "" {
		t.Fatalf("playwright-core lock %+v does not match %q", core, playwrightTargetVersion)
	}
}

func TestPlaywrightReconcileLifecycle(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("fixture uses the calling user and an unprivileged temporary directory")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "playwright")
	link := filepath.Join(dir, "bin/playwright")
	runtimeBin := filepath.Join(dir, "runtime")
	for _, path := range []string{filepath.Dir(link), runtimeBin} {
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// The fake runtime stands in for Node.js and the Playwright CLI. Marker
	// files in the runtime directory select failures.
	write(filepath.Join(runtimeBin, "node"), `#!/bin/sh
set -eu
runtime=`+runtimeBin+`
case "$1" in
    --version) echo v24.22.3; exit ;;
    -e)
        release=$5
        test "$NODE_PATH" = "$release/lib/node"
        test -f "$release/lib/node/playwright/index.js"
        test -d "$release/browsers/chromium-1"
        if [ "$4" = true ] && [ -e "$runtime/launch-fails" ]; then exit 3; fi
        exit ;;
esac
shift
case "$*" in
    --version) echo "Version $(cat "$runtime/version")" ;;
    "install-deps --dry-run chromium") test ! -e "$runtime/deps-missing" ;;
    "install chromium") mkdir -p "$PLAYWRIGHT_BROWSERS_PATH/chromium-1" ;;
    *) exit 4 ;;
esac
`)
	write(filepath.Join(runtimeBin, "npm"), `#!/bin/sh
set -eu
test "$1" = ci
case " $* " in
    *" --ignore-scripts "*) ;;
    *) exit 5 ;;
esac
mkdir -p node_modules/playwright
touch node_modules/playwright/cli.js
`)
	version := filepath.Join(runtimeBin, "version")
	write(version, playwrightTargetVersion)

	history := installedComponents{}
	var logs bytes.Buffer
	current := func() string {
		t.Helper()
		path, err := os.Readlink(filepath.Join(root, "current"))
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	reconcile := func(action string, apply, failure bool) {
		t.Helper()
		components := []component{inspectPlaywrightAt(root, link, runtimeBin, &logs)}
		report := planComponents(components, history, false)
		if got := report.Components[0].Action; got != action {
			t.Fatalf("action = %s, want %s (%+v)\n%s", got, action, report.Components[0], logs.String())
		}
		if apply {
			_, err := applyComponents(report, components, history, func() error { return nil })
			if (err != nil) != failure {
				t.Fatalf("apply %s: %v\n%s", action, err, logs.String())
			}
		}
	}

	// Missing system libraries need root to install.
	write(filepath.Join(runtimeBin, "deps-missing"), "")
	reconcile("install", true, true)
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("failed install published %s: %v", link, err)
	}
	if err := os.Remove(filepath.Join(runtimeBin, "deps-missing")); err != nil {
		t.Fatal(err)
	}
	reconcile("install", true, false)
	initial := current()
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(root, "current/bin/playwright") {
		t.Fatalf("public link = %q, %v", target, err)
	}
	shim, err := os.ReadFile(filepath.Join(root, initial, "lib/node/playwright/index.js"))
	if err != nil || !bytes.Contains(shim, []byte("PLAYWRIGHT_BROWSERS_PATH")) {
		t.Fatalf("module shim missing or does not select the bundled browsers: %v", err)
	}
	reconcile("none", false, false)

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	reconcile("repair", true, false)
	if got := current(); got != initial {
		t.Fatalf("link repair rebuilt the payload: %s -> %s", initial, got)
	}

	// An older recipe triggers an update; a failed launch keeps the old release.
	old := "versions/previous-recipe"
	if err := os.Symlink(filepath.Base(initial), filepath.Join(root, old)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(old, filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(runtimeBin, "launch-fails"), "")
	reconcile("update", true, true)
	if current() != old {
		t.Fatal("failed update displaced the working payload")
	}
	if entries, _ := os.ReadDir(filepath.Join(root, "versions")); len(entries) != 2 {
		t.Fatalf("failed release was not cleaned up: %v", entries)
	}
	if err := os.Remove(filepath.Join(runtimeBin, "launch-fails")); err != nil {
		t.Fatal(err)
	}
	reconcile("update", true, false)
	if current() == old {
		t.Fatal("update did not switch current")
	}

	// A CLI that reports another version is not healthy.
	write(version, "0.0.1")
	reconcile("repair", false, false)
	write(version, playwrightTargetVersion)

	// An unmanaged public entry blocks publication.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	write(link, "#!/bin/sh\n")
	reconcile("blocked", true, true)
}
