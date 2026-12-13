package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This suite runs on disposable Ubuntu runners. It uses the ordinary
// provisioning functions, including staged publication and installer checks.
func TestUpdateRuntimeInstall(t *testing.T) {
	requireUpdateSmoke(t)
	project := "/home/lumiqo/.local/share/lumiqot/python-analysis"
	before, err := os.Lstat(project)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := setupHostAPT(true, strings.NewReader(""), os.Stderr); err != nil {
		t.Fatal(err)
	}
	if err := provisionEnvironment(os.Stderr); err != nil {
		t.Fatal(err)
	}
	if !managedEnvironmentReady() {
		t.Fatalf("installed environment is unhealthy: %v", environmentHealth())
	}
	if _, err := os.Lstat(filepath.Join(environmentBin, "python-analysis")); !os.IsNotExist(err) {
		t.Fatalf("expected the new payload to omit the analysis launcher, got %v", err)
	}
	after, err := os.Lstat(project)
	if before == nil {
		if !os.IsNotExist(err) {
			t.Fatalf("expected the analysis project to remain absent, got %v", err)
		}
	} else if err != nil || !os.SameFile(before, after) || before.ModTime() != after.ModTime() {
		t.Fatalf("existing analysis project changed during provisioning: %v", err)
	}
}

func TestUpdateCLIInstall(t *testing.T) {
	requireUpdateSmoke(t)
	if err := provisionHF(os.Stderr); err != nil {
		t.Fatal(err)
	}
	if _, ready := hfHealth(hfRoot, hfLink); !ready {
		t.Fatal("installed hf is unhealthy")
	}
	if err := installPi(piRoot, piLink, environmentBin, os.Stderr); err != nil {
		t.Fatal(err)
	}
	testPiRPC(t)
	if err := installPlaywright(playwrightRoot, playwrightLink, environmentBin, os.Stderr); err != nil {
		t.Fatal(err)
	}
	if c := inspectPlaywright(os.Stderr); !c.ready {
		t.Fatalf("installed playwright is unhealthy: %+v", c)
	}
	// Plain node resolves the managed module from an unrelated directory.
	cmd := exec.Command("/usr/sbin/runuser", "-u", piServiceUser, "--", "/usr/bin/env", "-i", "HOME=/tmp",
		"PATH=/usr/bin:/bin", "/usr/local/bin/node", "-p", `require("fs").realpathSync(require.resolve("playwright"))`)
	cmd.Dir = "/tmp"
	output, err := cmd.Output()
	if err != nil || !strings.HasPrefix(string(output), playwrightRoot+"/versions/") {
		t.Fatalf("global playwright module resolved to %q: %v", output, err)
	}
}

func requireUpdateSmoke(t *testing.T) {
	t.Helper()
	if os.Getenv("LUMIQO_INSTALL_SMOKE") != "1" {
		t.Skip("requires a disposable Ubuntu runner")
	}
	if os.Geteuid() != 0 {
		t.Fatal("installer smoke requires root")
	}
}

func testPiRPC(t *testing.T) {
	t.Helper()
	// Use a directory directly below /tmp so runuser can traverse to it.
	home, err := os.MkdirTemp("", "pi-rpc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	if output, err := exec.Command("chown", piServiceUser, home).CombinedOutput(); err != nil {
		t.Fatalf("prepare pi RPC home: %v: %s", err, output)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/runuser", "-u", piServiceUser, "--",
		"/usr/bin/timeout", "-k", "1s", "20s", "/usr/bin/env", "-i", "HOME="+home, "PI_CODING_AGENT_DIR="+home+"/agent",
		"XDG_CONFIG_HOME="+home, "XDG_CACHE_HOME="+home, "XDG_DATA_HOME="+home,
		"PATH=/usr/bin:/bin", "LANG=C.UTF-8", piLink, "--mode", "rpc", "--no-session")
	cmd.Dir, cmd.Stderr = home, os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stdin.Close()
		cancel()
		_ = cmd.Wait()
	}()
	if _, err := io.WriteString(stdin, "{\"id\":\"smoke\",\"type\":\"get_state\"}\n"); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		var response struct {
			ID, Type, Command string
			Success           bool
			Data              map[string]json.RawMessage
		}
		if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
			t.Fatalf("invalid JSONL response: %v", err)
		}
		if response.Type == "response" && response.ID == "smoke" {
			if response.Command != "get_state" || !response.Success || response.Data == nil {
				t.Fatalf("unexpected pi get_state response: %s", scanner.Bytes())
			}
			return
		}
	}
	t.Fatalf("no pi get_state response: %v %v", scanner.Err(), ctx.Err())
}
