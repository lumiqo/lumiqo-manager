package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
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
	requireUpdateSmoke(t)
	if _, err := os.Lstat(natsRoot + "/current"); !os.IsNotExist(err) {
		t.Fatal("NATS installer smoke requires a fresh host")
	}
	locked := managedVersionLock["nats-server"]
	t.Cleanup(func() { managedVersionLock["nats-server"] = locked })
	managedVersionLock["nats-server"] = json.RawMessage(previousNATSServer)

	manager := func(args ...string) {
		t.Helper()
		if err := run(args, nil, io.Discard, os.Stderr); err != nil {
			t.Fatal(err)
		}
	}
	manager("install", "nats")
	checkLiveNATSServer(t, "2.15.2")

	runCLI := func(profile string, args ...string) (string, error) {
		t.Helper()
		flags := []string{"--no-context", "--server", natsURL, "--timeout", "1s"}
		if profile != "" {
			flags = append(flags, "--nkey", natsConfig+"/keys/"+profile+".nk", "--inbox-prefix", "_INBOX."+profile)
		}
		out, err := exec.Command("/usr/local/bin/nats", append(flags, args...)...).CombinedOutput()
		return string(out), err
	}
	check := func(want, profile string, args ...string) string {
		t.Helper()
		out, err := runCLI(profile, args...)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("%s %v: want %q, got %q (%v)", profile, args, want, out, err)
		}
		return out
	}
	deny := func(profile string, args ...string) {
		t.Helper()
		out, _ := runCLI(profile, args...)
		lower := strings.ToLower(out)
		if !strings.Contains(lower, "permissions violation") && !strings.Contains(lower, "authorization violation") {
			t.Fatalf("%s %v: expected permission error, got %q", profile, args, out)
		}
	}
	check(`"stream":"LUMIQO_EVENTS"`, "worker", "request", "--raw", "lumiqo.events.smoke", "production-smoke")
	check(`"stream":"LUMIQO_TEST"`, "ai", "request", "--raw", "lumiqo.test.smoke", "test-smoke")
	check("SMOKE", "admin", "consumer", "add", "LUMIQO_EVENTS", "SMOKE", "--pull", "--ack=explicit", "--deliver=all", "--defaults")
	check("production-smoke", "workflow", "consumer", "next", "LUMIQO_EVENTS", "SMOKE")

	verifyStore := func() {
		t.Helper()
		out := check("LUMIQO_EVENTS", "admin", "consumer", "info", "LUMIQO_EVENTS", "SMOKE", "--json")
		var consumer struct {
			AckFloor struct {
				StreamSeq int `json:"stream_seq"`
			} `json:"ack_floor"`
		}
		if err := json.Unmarshal([]byte(out), &consumer); err != nil || consumer.AckFloor.StreamSeq != 1 {
			t.Fatalf("workflow ACK was not persisted: %q (%v)", out, err)
		}
		check("cHJvZHVjdGlvbi1zbW9rZQ==", "ai", "request", "--raw", "lumiqo.read.events.get", `{"seq":1}`)
		check("dGVzdC1zbW9rZQ==", "ai", "request", "--raw", "$JS.API.STREAM.MSG.GET.LUMIQO_TEST", `{"seq":1}`)
	}
	verifyStore()
	manager("install", "nats")
	verifyStore()

	if _, err := natsSystemctl("restart"); err != nil {
		t.Fatal(err)
	}
	manager("install", "nats")
	verifyStore()

	managedVersionLock["nats-server"] = locked
	manager("install", "nats")
	if !natsBinariesReady(natsRoot + "/current") {
		t.Fatal("NATS server and CLI did not upgrade to the lock")
	}
	verifyStore()

	deny("", "request", "--raw", "lumiqo.events.smoke", "unauthenticated")
	deny("ai", "request", "--raw", "lumiqo.events.smoke", "forbidden")
	deny("workflow", "request", "--raw", "lumiqo.events.smoke", "forbidden")
	deny("worker", "request", "--raw", "lumiqo.test.smoke", "forbidden")
	deny("ai", "request", "--raw", "$JS.API.STREAM.DELETE.LUMIQO_EVENTS", "{}")
	deny("ai", "request", "--raw", "$JS.API.CONSUMER.MSG.NEXT.LUMIQO_EVENTS.SMOKE", "1")
	deny("worker", "request", "--raw", "$JS.API.STREAM.MSG.GET.LUMIQO_EVENTS", `{"seq":1}`)
	deny("workflow", "request", "--raw", "$JS.API.STREAM.MSG.GET.LUMIQO_TEST", `{"seq":1}`)

	manager("service", "disable", "nats")
	manager("install", "nats")
	if got := natsStatus(); got.Desired != "disabled" || got.State != "inactive" {
		t.Fatalf("reinstall did not preserve disabled state: %+v", got)
	}
	manager("services")
	manager("tools", "list")
	manager("service", "enable", "nats")
	verifyStore()

	path := natsConfig + "/streams.json"
	drift := strings.Replace(defaultNATSStreams, "1073741824", "1048576", 1)
	if err := os.WriteFile(path, []byte(drift), 0644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.WriteFile(path, []byte(defaultNATSStreams), 0644); err != nil {
			t.Error(err)
		}
	})
	err := run([]string{"install", "nats"}, nil, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "LUMIQO_EVENTS differs") {
		t.Fatalf("expected stream drift report, got %v", err)
	}
	check(`"max_bytes":1073741824`, "ai", "request", "--raw", "lumiqo.read.events.info", "{}")
	verifyStore()
}

func checkLiveNATSServer(t *testing.T, version string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", "127.0.0.1:4222", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Version      string
		Host         string
		Port         int
		AuthRequired bool `json:"auth_required"`
	}
	if !strings.HasPrefix(line, "INFO ") {
		t.Fatalf("expected NATS INFO greeting, got %q", line)
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "INFO ")), &info); err != nil {
		t.Fatal(err)
	}
	if info.Version != version || info.Host != "127.0.0.1" || info.Port != 4222 || !info.AuthRequired {
		t.Fatalf("unexpected NATS listener configuration: %+v", info)
	}
}
