package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// An official previous server release lets the smoke test exercise an actual
// binary upgrade against populated JetStream stores on both CI architectures.
const previousNATSServer = `{
  "version": "2.15.2",
  "assets": {
    "amd64": {
      "url": "https://github.com/nats-io/nats-server/releases/download/v2.15.2/nats-server-v2.15.2-linux-amd64.tar.gz",
      "sha256": "67cb8e10bc6f0c4b47f75a728529a20953dbae2a4f9a4a52ae8517d65ae303ff"
    },
    "arm64": {
      "url": "https://github.com/nats-io/nats-server/releases/download/v2.15.2/nats-server-v2.15.2-linux-arm64.tar.gz",
      "sha256": "bc2c788dcbf2849af749564e06a0d48c19bced851f2d68a2e21c54d078949b28"
    }
  }
}`

func TestNATSInstall(t *testing.T) {
	server, cli := os.Getenv("LUMIQO_NATS_SERVER_TEST"), os.Getenv("LUMIQO_NATS_CLI_TEST")
	previous := ""
	if server == "" || cli == "" {
		requireUpdateSmoke(t)
		binaries, older := t.TempDir(), t.TempDir()
		for _, name := range natsTools {
			if err := unpackNATSBinary(binaries, name); err != nil {
				t.Fatal(err)
			}
		}
		locked := managedVersionLock["nats-server"]
		managedVersionLock["nats-server"] = json.RawMessage(previousNATSServer)
		err := unpackNATSBinary(older, "nats-server")
		managedVersionLock["nats-server"] = locked
		if err != nil {
			t.Fatal(err)
		}
		server, cli = filepath.Join(binaries, "nats-server"), filepath.Join(binaries, "nats")
		previous = filepath.Join(older, "nats-server")
	}
	dir := filepath.Join(t.TempDir(), "config")
	uid := os.Getuid()
	if uid == 0 {
		uid = lumiqoUID()
		if uid <= 0 {
			t.Fatal("disposable runner needs a Lumiqot runtime account")
		}
	}
	token, err := configureNATS(dir, uid)
	if err != nil {
		t.Fatal(err)
	}
	clientPath := filepath.Join(dir, "clients", strconv.Itoa(uid)+".env")
	for _, path := range []string{filepath.Join(dir, "token.env"), clientPath} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("expected mode 0600 on %s: %v", path, err)
		}
	}
	env, err := os.ReadFile(clientPath)
	if err != nil || string(env) != "NATS_URL="+natsURL+"\nNATS_TOKEN="+token+"\n" {
		t.Fatalf("client connection information differs from Manager's token source: %v", err)
	}
	stream, err := parseNATSStream(strings.NewReader(defaultNATSStreams))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "limits.conf"), []byte("max_file_store: 2147483648\nmax_memory_store: 134217728\n"), 0644); err != nil {
		t.Fatal(err)
	}
	const listener = `listen: "127.0.0.1:4222"`
	if !strings.Contains(natsConfiguration, listener) || !strings.Contains(natsConfiguration, natsStore) {
		t.Fatal("cannot isolate the listener and data directory in the embedded NATS configuration")
	}
	config := strings.Replace(natsConfiguration, listener, "host: 127.0.0.1\nport: -1", 1)
	config = strings.Replace(config, natsStore, filepath.Join(dir, "store"), 1)
	config += fmt.Sprintf("\nports_file_dir: %q\n", dir)
	if err := validateNATSConfig(server, dir, []byte(config), token); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(configPath, []byte(config), 0644); err != nil {
		t.Fatal(err)
	}
	first := server
	if previous != "" {
		first = previous
	}
	endpoint, stop := startTestNATS(t, first, configPath, token)
	for _, bad := range []string{"", strings.Repeat("0", 64)} {
		if _, err := natsCLI(cli, endpoint, bad, "stream", "ls"); err == nil {
			t.Fatal("unexpected access without the shared token")
		}
	}
	if err := initializeNATSStream(cli, endpoint, token, stream, io.Discard); err != nil {
		t.Fatal(err)
	}
	check := func(endpoint, want string, args ...string) {
		t.Helper()
		out, err := natsCLI(cli, endpoint, token, args...)
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("%v: want %q, got %q (%v)", args, want, out, err)
		}
	}
	check(endpoint, `"stream":"LUMIQO_EVENTS"`, "request", "--raw", "lumiqo.events.workflow.test", "workflow-event")
	check(endpoint, "WORKFLOW_TEST", "consumer", "add", stream.Name, "WORKFLOW_TEST", "--pull", "--ack=explicit", "--deliver=all", "--defaults")
	check(endpoint, "workflow-event", "consumer", "next", stream.Name, "WORKFLOW_TEST")

	reapply := func(endpoint string) {
		t.Helper()
		preserved, err := configureNATS(dir, uid)
		if err != nil || token != preserved {
			t.Fatalf("reapply did not preserve the token: %v", err)
		}
		if err := initializeNATSStream(cli, endpoint, token, stream, io.Discard); err != nil {
			t.Fatal(err)
		}
		response, err := natsCLI(cli, endpoint, token, "consumer", "info", stream.Name, "WORKFLOW_TEST", "--json")
		var info struct {
			AckFloor struct {
				StreamSeq int `json:"stream_seq"`
			} `json:"ack_floor"`
		}
		if err != nil || json.Unmarshal(response, &info) != nil || info.AckFloor.StreamSeq != 1 {
			t.Fatalf("workflow ACK was not preserved: %v (%s)", err, response)
		}
		check(endpoint, "d29ya2Zsb3ctZXZlbnQ=", "request", "--raw", "$JS.API.STREAM.MSG.GET."+stream.Name, `{"seq":1}`)
	}
	reapply(endpoint)
	stop()
	endpoint, _ = startTestNATS(t, server, configPath, token)
	reapply(endpoint)
	drift := stream
	drift.MaxBytes /= 2
	if err := initializeNATSStream(cli, endpoint, token, drift, io.Discard); err == nil || !strings.Contains(err.Error(), "LUMIQO_EVENTS differs") {
		t.Fatalf("expected stream drift report, got %v", err)
	}
	reapply(endpoint)
}

func startTestNATS(t *testing.T, binary, config, token string) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary, "-c", config)
	cmd.Env = []string{"NATS_TOKEN=" + token}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	stop := sync.OnceFunc(func() {
		defer cancel()
		// systemd stops the service with SIGTERM so JetStream can flush
		// asynchronous consumer state before we reopen the store.
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			cancel()
			<-done
			t.Error("test NATS server did not shut down after SIGTERM")
		}
	})
	t.Cleanup(stop)
	path := filepath.Join(filepath.Dir(config), fmt.Sprintf("%s_%d.ports", filepath.Base(binary), cmd.Process.Pid))
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		var ports struct {
			NATS []string `json:"nats"`
		}
		data, err := os.ReadFile(path)
		if err == nil && json.Unmarshal(data, &ports) == nil && len(ports.NATS) == 1 &&
			strings.HasPrefix(ports.NATS[0], "nats://127.0.0.1:") {
			return ports.NATS[0], stop
		}
		select {
		case <-done:
			t.Fatal("test NATS server exited before opening a loopback listener")
		case <-deadline.C:
			t.Fatal("test NATS server did not advertise a loopback listener")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestLegacyNATSIsPreserved(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")
	store := filepath.Join(dir, "store")
	legacy := filepath.Join(store, "jetstream", "EVENTS")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkLegacyNATS(dir, store); err == nil || !strings.Contains(err.Error(), "legacy NATS") {
		t.Fatalf("expected legacy diagnosis, got %v", err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatal(err)
	}
}
