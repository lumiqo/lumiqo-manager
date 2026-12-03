package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const hfRoot = "/opt/lumiqo/hf"
const hfLink = "/usr/local/bin/hf"

//go:embed install-hf.sh
var hfInstaller string

//go:embed hf/pyproject.toml
var hfProject string

//go:embed hf/uv.lock
var hfLock string

func hfRevision() string {
	revision := sha256.Sum256([]byte(hfInstaller + hfProject + hfLock))
	return fmt.Sprintf("%x", revision[:12])
}

func hfHealth(root, link string) (string, bool) {
	target, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil || filepath.Dir(target) != "versions" || !strings.HasPrefix(target, "versions/"+hfRevision()+"-") {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(root, "current/.complete")); err != nil {
		return "", false
	}
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(root, "current/bin/hf") {
		return "", false
	}
	scratch, err := os.MkdirTemp("", "lumiqo-hf-health-")
	if err != nil {
		return "", false
	}
	defer os.RemoveAll(scratch)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(root, "current/bin/hf"), "version")
	cmd.Dir = scratch
	cmd.Env = []string{"HOME=" + scratch, "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "HF_HUB_DISABLE_UPDATE_CHECK=1",
		"HF_HUB_OFFLINE=1", "HF_HUB_DISABLE_TELEMETRY=1"}
	output, err := cmd.Output()
	version := strings.TrimSpace(string(output))
	return version, err == nil && version != ""
}

func inspectHF(stderr io.Writer) component {
	version, ready := hfHealth(hfRoot, hfLink)
	_, err := os.Lstat(filepath.Join(hfRoot, "current"))
	return component{name: "hf", policy: "required", present: err == nil, ready: ready, currentVersion: version,
		install: func() error { return provisionHF(stderr) }}
}

func provisionHF(stderr io.Writer) error {
	inputs, err := os.MkdirTemp("", "lumiqo-hf-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(inputs)
	for name, contents := range map[string]string{"pyproject.toml": hfProject, "uv.lock": hfLock} {
		if err := os.WriteFile(filepath.Join(inputs, name), []byte(contents), 0600); err != nil {
			return err
		}
	}
	cmd := exec.Command("/bin/bash", "-s", "--", hfRoot, inputs, hfRevision(), runtime.GOARCH, hfLink)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8"}
	cmd.Stdin = strings.NewReader(hfInstaller)
	cmd.Stdout, cmd.Stderr = stderr, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("provision Hugging Face CLI: %w", err)
	}
	return nil
}
