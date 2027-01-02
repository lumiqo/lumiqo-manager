package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiLockMatchesPin(t *testing.T) {
	var lock struct {
		Packages map[string]struct {
			Version   string
			Integrity string
		}
	}
	if err := json.Unmarshal([]byte(piLock), &lock); err != nil {
		t.Fatal(err)
	}
	pkg := lock.Packages["node_modules/@earendil-works/pi-coding-agent"]
	if piTargetVersion == "" || pkg.Version != piTargetVersion || pkg.Integrity == "" {
		t.Fatalf("pi lock version %q does not match pin %q with integrity", pkg.Version, piTargetVersion)
	}
	var project struct {
		Dependencies map[string]string
	}
	if err := json.Unmarshal([]byte(piProject), &project); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pi-web-access", "pi-subagents"} {
		pkg := lock.Packages["node_modules/"+name]
		if pkg.Version == "" || pkg.Version != project.Dependencies[name] || pkg.Integrity == "" {
			t.Errorf("%s is missing a matching version and integrity in the npm lock", name)
		}
	}
}

func TestPiReconcileLifecycle(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("fixture uses the calling user and an unprivileged temporary directory")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "pi")
	link := filepath.Join(dir, "bin/pi")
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
	node := filepath.Join(runtimeBin, "node")
	fakeNode := `#!/bin/sh
set -eu
case "$1" in
    --version) echo v24.22.3 ;;
    */check-tools.mjs)
        test "$(stat -c %a "$(dirname "$1")/package.json")" = 644
        test "$(stat -c %a "$(dirname "$1")/package-lock.json")" = 644
        test "$PI_SUBAGENT_MAX_DEPTH" = 1
        test "$PI_SUBAGENT_MAX_SPAWNS_PER_SESSION" = 4
        test "$PI_SUBAGENT_MAX_SPAWNS_PER_RUN" = 4
        test -e "$PI_CODING_AGENT_DIR/pi-web-access"
        test -e "$PI_CODING_AGENT_DIR/pi-subagents"
        test ! -e "$(dirname "$1")/broken-extension"
        ;;
    *) exec "$@" ;;
esac
`
	write(node, fakeNode)
	npm := filepath.Join(runtimeBin, "npm")
	validNpm := `#!/bin/sh
set -eu
test "$1" = ci
shift
case " $* " in
    *" --ignore-scripts "*) ;;
    *) exit 5 ;;
esac
mkdir -p node_modules/.bin
cat > node_modules/.bin/pi <<'PI'
#!/bin/sh
set -eu
test "$HOME" = "$PWD"
test "$PI_CODING_AGENT_DIR" = "$HOME/agent"
test "${NODE_OPTIONS-unset}" = unset
test "${OPENAI_API_KEY-unset}" = unset
case "$1" in
    --version) echo "` + piTargetVersion + `" ;;
    --help) echo usage ;;
    install)
        mkdir -p "$PI_CODING_AGENT_DIR"
        touch "$PI_CODING_AGENT_DIR/${2##*/}"
        ;;
    *) exit 6 ;;
esac
PI
chmod +x node_modules/.bin/pi
`
	write(npm, validNpm)
	agentDir := filepath.Join(dir, "home/.pi/agent")
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	models := filepath.Join(agentDir, "models.json")
	t.Setenv("NODE_OPTIONS", "test-caller-option")
	t.Setenv("OPENAI_API_KEY", "test-caller-credential")

	history := installedComponents{"pi": true}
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
		components := []component{inspectPiAt(root, link, runtimeBin, &logs)}
		report := planComponents(components, history, false)
		if got := report.Components[0].Action; got != action {
			t.Fatalf("action = %s, want %s (%+v)", got, action, report.Components[0])
		}
		if apply {
			_, err := applyComponents(report, components, history, func() error { return nil })
			if (err != nil) != failure {
				t.Fatalf("apply %s: %v\n%s", action, err, logs.String())
			}
		}
	}
	reconcile("install", false, false)
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("plan created payload state: %v", err)
	}
	reconcile("install", true, false)
	initial := current()
	if data, err := os.ReadFile(models); err != nil || string(data) != piModels {
		t.Fatalf("default models.json not placed: %v", err)
	}
	if info, err := os.Stat(models); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("default models.json mode: %v, %v", info, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(agentDir, ".models.json.*")); len(leftovers) != 0 {
		t.Fatalf("temporary catalog files left: %v", leftovers)
	}
	custom := `{"providers":{}}`
	write(models, custom)

	write(npm, "#!/bin/sh\nexit 7\n")
	reconcile("none", true, false)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	reconcile("repair", true, false)
	if got := current(); got != initial {
		t.Fatalf("idempotence/link repair changed payload from %s to %s", initial, got)
	}
	// Use an older recipe revision with the same working executable.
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
	if err := os.Remove(node); err != nil {
		t.Fatal(err)
	}
	reconcile("update", true, true)
	write(node, fakeNode)
	reconcile("update", true, true)
	write(npm, strings.Replace(validNpm, "--help) echo usage", "--help) exit 9", 1))
	reconcile("update", true, true)
	write(npm, validNpm+"touch broken-extension\n")
	reconcile("update", true, true)
	if current() != old || !piSmoke(link, piTargetVersion) {
		t.Fatal("failed update displaced the working payload")
	}
	write(npm, validNpm)
	reconcile("update", true, false)
	if current() == old || !piSmoke(filepath.Join(root, initial, "bin/pi"), piTargetVersion) {
		t.Fatal("update failed to switch current or retain the old payload")
	}
	if data, err := os.ReadFile(models); err != nil || string(data) != custom {
		t.Fatalf("update replaced the user's models.json: %q, %v", data, err)
	}
	if err := os.Remove(filepath.Join(root, current(), "bin/pi")); err != nil {
		t.Fatal(err)
	}
	reconcile("repair", true, false)
	reconcile("none", false, false)

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	write(link, "unmanaged")
	reconcile("blocked", true, true)
	if data, err := os.ReadFile(link); err != nil || string(data) != "unmanaged" {
		t.Fatalf("unmanaged entry changed: %q, %v", data, err)
	}
}

func TestPiPATHWarningAndUnknownAuth(t *testing.T) {
	dir := t.TempDir()
	manual := filepath.Join(dir, "pi")
	if err := os.WriteFile(manual, []byte("#!/bin/sh\nexit 99\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	link := filepath.Join(t.TempDir(), "pi")
	conflicts, warnings := piPaths(piRoot, link, dir, dir)
	if len(conflicts) != 0 || len(warnings) != 1 || !strings.Contains(warnings[0], manual) {
		t.Fatalf("unexpected path report: %v, %v", conflicts, warnings)
	}
	var stdout bytes.Buffer
	if err := run([]string{"auth", "--provider", "openai"}, nil, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	var states map[string]string
	if err := json.Unmarshal(stdout.Bytes(), &states); err != nil || states["pi"] != "unverified" {
		t.Fatalf("unexpected auth report: %q (%v)", stdout.String(), err)
	}
}

func TestPiRechecksAfterEnvironment(t *testing.T) {
	updated := false
	components := []component{
		{name: "environment", policy: "required", install: func() error {
			updated = true
			return nil
		}},
		{name: "pi", policy: "required", ready: true, refresh: func() component {
			if !updated {
				t.Fatal("pi checked before environment apply")
			}
			return component{name: "pi", conflicts: []string{"unmanaged pi"}}
		}},
		{name: "distribution", policy: "required", install: func() error {
			t.Fatal("distribution applied after pi failure")
			return nil
		}},
	}
	history := installedComponents{"environment": true}
	report, err := applyComponents(planComponents(components, history, false), components, history, func() error { return nil })
	if err == nil || !strings.Contains(err.Error(), "unmanaged pi") || report.Components[1].Action != "blocked" {
		t.Fatalf("unexpected apply result: %+v, %v", report, err)
	}
}

func TestPiDefaultModels(t *testing.T) {
	var catalog struct {
		Providers map[string]struct {
			BaseURL string `json:"baseUrl"`
			API     string
			Models  []struct {
				ID            string
				ContextWindow int
				MaxTokens     int
				Reasoning     bool
			}
		}
	}
	if err := json.Unmarshal([]byte(piModels), &catalog); err != nil {
		t.Fatal(err)
	}
	ollama := catalog.Providers["ollama"]
	if ollama.API != "openai-completions" || ollama.BaseURL == "" || len(ollama.Models) != 1 {
		t.Fatalf("unexpected ollama provider: %+v", ollama)
	}
	if m := ollama.Models[0]; m.ID != "qwen4-pi:latest" || m.ContextWindow != 65536 || !m.Reasoning {
		t.Fatalf("unexpected default model: %+v", m)
	}
}

func TestCachedPiSmoke(t *testing.T) {
	dir := t.TempDir()
	release := filepath.Join(dir, "versions/release")
	runtimeBin := filepath.Join(dir, "runtime/bin")
	for _, path := range []string{filepath.Join(release, "bin/pi"), filepath.Join(release, ".complete"), filepath.Join(runtimeBin, "node")} {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(release, "bin/pi")
	cache := filepath.Join(dir, "cache/pi-smoke.json")
	runs, healthy := 0, true
	smoke := func(string, string) bool { runs++; return healthy }
	check := func(want bool, wantRuns int) {
		t.Helper()
		if got := cachedPiSmoke(cache, entry, piTargetVersion, runtimeBin, smoke); got != want || runs != wantRuns {
			t.Fatalf("cachedPiSmoke = %v after %d runs, want %v after %d", got, runs, want, wantRuns)
		}
	}
	check(true, 1)
	check(true, 1)
	// Another runtime invalidates the record.
	if err := os.WriteFile(filepath.Join(runtimeBin, "node"), []byte("newer"), 0755); err != nil {
		t.Fatal(err)
	}
	check(true, 2)
	check(true, 2)
	// An expired record runs the test again.
	var record piSmokeRecord
	data, _ := os.ReadFile(cache)
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record.VerifiedAt = record.VerifiedAt.Add(-piSmokeCacheAge)
	if err := writePiSmokeRecord(cache, record); err != nil {
		t.Fatal(err)
	}
	check(true, 3)
	// Failures are not cached and drop an older success.
	if err := os.WriteFile(filepath.Join(release, ".complete"), []byte("rebuilt"), 0644); err != nil {
		t.Fatal(err)
	}
	healthy = false
	check(false, 4)
	check(false, 5)
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("failed smoke left a cache record: %v", err)
	}
	healthy = true
	check(true, 6)
	// A missing launcher is never reported from the cache.
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	healthy = false
	check(false, 7)
	// Without a cache location every read runs the test.
	healthy = true
	if err := os.WriteFile(entry, []byte("x"), 0755); err != nil {
		t.Fatal(err)
	}
	cache = ""
	check(true, 8)
	check(true, 9)
}
