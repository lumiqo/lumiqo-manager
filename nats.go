package main

import (
	"bytes"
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
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"text/template"
	"time"
)

const (
	natsRoot     = "/opt/lumiqo/nats"
	natsConfig   = "/etc/lumiqo/nats"
	natsUnit     = "lumiqo-nats.service"
	natsUnitPath = "/usr/local/lib/systemd/system/" + natsUnit
	natsURL      = "nats://127.0.0.1:4222"
)

var (
	//go:embed nats.conf
	natsConfiguration string
	//go:embed lumiqo-nats.service
	natsUnitContents string

	natsTemplate  = template.Must(template.New("nats.conf").Parse(natsConfiguration))
	natsPublicKey = regexp.MustCompile(`^U[A-Z2-7]{55}$`)
	natsTools     = []string{"nats-server", "nats"}
	natsProfiles  = []string{"admin", "admin-test", "worker", "workflow", "ai"}
)

func natsCommand(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent", "LANG=C.UTF-8"}
	return cmd.Output()
}

func natsSystemctl(args ...string) (string, error) {
	out, err := natsCommand(90*time.Second, "/usr/bin/systemctl", append(args, natsUnit)...)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) != 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
	}
	return strings.TrimSpace(string(out)), err
}

type natsServiceStatus struct {
	Desired  string `json:"desired"`
	State    string `json:"state"`
	fragment string
}

func natsStatus() natsServiceStatus {
	data, err := natsCommand(3*time.Second, "/usr/bin/systemctl", "show", "--property=UnitFileState,ActiveState,FragmentPath", natsUnit)
	if err != nil {
		return natsServiceStatus{Desired: "unknown", State: "unknown"}
	}
	s := natsServiceStatus{Desired: "absent", State: "unknown"}
	for _, field := range strings.Split(string(data), "\n") {
		switch key, value, _ := strings.Cut(field, "="); key {
		case "UnitFileState":
			if value != "" {
				s.Desired = value
			}
		case "ActiveState":
			s.State = value
		case "FragmentPath":
			s.fragment = value
		}
	}
	return s
}

func natsReleaseID() string {
	hash := sha256.Sum256([]byte(lockInputs(natsTools...)))
	return fmt.Sprintf("%x", hash[:10])
}

func inspectNATS(apply bool, stderr io.Writer) component {
	status := natsStatus()
	target, _ := os.Readlink(natsRoot + "/current")
	versionsReady := target == "versions/"+natsReleaseID() && natsBinariesReady(natsRoot+"/current")
	unit, _ := os.ReadFile(natsUnitPath)
	ready := versionsReady && string(unit) == natsUnitContents &&
		((status.Desired == "enabled" && status.State == "active") ||
			((status.Desired == "disabled" || strings.HasPrefix(status.Desired, "masked")) && status.State == "inactive"))
	c := component{name: "nats", policy: "required", present: target != "" || len(unit) != 0, ready: ready,
		targetVersion: lockedVersion("nats-server") + " / " + lockedVersion("nats"),
		install:       func() error { return provisionNATS(stderr) }}
	if ready && apply {
		// Stream verification needs the root-only admin keys.
		c.action = "verify"
	}
	if c.present && !ready {
		c.action = "repair"
		if !versionsReady && target != "" && target != "versions/"+natsReleaseID() {
			c.action = "update"
		}
	}
	if err := natsSupported(); err != nil {
		c.conflicts = append(c.conflicts, err.Error())
	}
	if err := status.checkUnit(); err != nil {
		c.conflicts = append(c.conflicts, err.Error())
	}
	if err := checkNATSLinks(); err != nil {
		c.conflicts = append(c.conflicts, err.Error())
	}
	return c
}

func (s natsServiceStatus) checkUnit() error {
	if s.Desired == "unknown" {
		return errors.New("NATS requires a running systemd system manager")
	}
	if s.fragment != "" && s.fragment != natsUnitPath && s.fragment != "/dev/null" {
		return fmt.Errorf("unmanaged NATS systemd unit at %s", s.fragment)
	}
	return nil
}

func natsSupported() error {
	info := host()
	if info.OS != "linux" || info.Distro != "ubuntu" || info.Release != "24.04" ||
		(info.Arch != "amd64" && info.Arch != "arm64") {
		return errors.New("NATS provisioning requires Ubuntu 24.04 on amd64 or arm64")
	}
	return nil
}

func natsBinariesReady(dir string) bool {
	for _, name := range natsTools {
		out, err := natsCommand(5*time.Second, filepath.Join(dir, name), "--version")
		version := strings.TrimSpace(string(out))
		if err != nil || (version != lockedVersion(name) && version != "nats-server: v"+lockedVersion(name)) {
			return false
		}
	}
	return true
}

func checkNATSLinks() error {
	for _, name := range natsTools {
		path := "/usr/local/bin/" + name
		target, err := os.Readlink(path)
		if !errors.Is(err, os.ErrNotExist) && (err != nil || target != natsRoot+"/current/"+name) {
			return fmt.Errorf("unmanaged NATS executable at %s", path)
		}
	}
	return nil
}

func stageNATSRelease() (string, error) {
	versions := natsRoot + "/versions"
	release := filepath.Join(versions, natsReleaseID())
	if err := os.MkdirAll(versions, 0755); err != nil {
		return "", err
	}
	if !natsBinariesReady(release) {
		staging, err := os.MkdirTemp(versions, ".setup-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(staging)
		for _, name := range natsTools {
			if err := unpackNATSBinary(staging, name); err != nil {
				return "", err
			}
		}
		if !natsBinariesReady(staging) {
			return "", errors.New("staged NATS binaries failed version checks")
		}
		if err := os.MkdirAll(release, 0755); err != nil {
			return "", err
		}
		for _, name := range natsTools {
			if err := os.Rename(filepath.Join(staging, name), filepath.Join(release, name)); err != nil {
				return "", err
			}
		}
	}
	return release, nil
}

func publishNATSRelease(release string) error {
	if err := os.MkdirAll("/usr/local/bin", 0755); err != nil {
		return err
	}
	if err := replaceLink(natsRoot+"/current", "versions/"+filepath.Base(release)); err != nil {
		return err
	}
	for _, name := range natsTools {
		if err := replaceLink("/usr/local/bin/"+name, natsRoot+"/current/"+name); err != nil {
			return err
		}
	}
	return nil
}

func unpackNATSBinary(staging, name string) error {
	var entry struct {
		Assets map[string]struct{ URL, SHA256 string }
	}
	if err := json.Unmarshal(managedVersionLock[name], &entry); err != nil {
		return err
	}
	asset := entry.Assets[runtime.GOARCH]
	if !strings.HasPrefix(asset.URL, "https://github.com/nats-io/") || len(asset.SHA256) != 64 {
		return fmt.Errorf("missing locked artifact for %s on %s", name, runtime.GOARCH)
	}
	archive := filepath.Join(staging, "archive")
	if _, err := natsCommand(190*time.Second, "/usr/bin/curl", "--fail", "--silent", "--show-error",
		"--location", "--retry", "2", "--connect-timeout", "15", "--max-time", "180", "--output", archive, asset.URL); err != nil {
		return fmt.Errorf("download %s: %w", name, err)
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	digest := sha256.New()
	_, err = io.Copy(digest, file)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if fmt.Sprintf("%x", digest.Sum(nil)) != asset.SHA256 {
		return fmt.Errorf("SHA-256 mismatch for %s", name)
	}
	version := lockedVersion(name)
	var binary []byte
	if name == "nats-server" {
		member := "nats-server-v" + version + "-linux-" + runtime.GOARCH + "/nats-server"
		binary, err = natsCommand(30*time.Second, "/usr/bin/tar", "-xOzf", archive, member)
	} else {
		member := "nats-" + version + "-linux-" + runtime.GOARCH + "/nats"
		binary, err = natsCommand(30*time.Second, "/usr/bin/unzip", "-p", archive, member)
	}
	if err != nil {
		return fmt.Errorf("extract %s: %w", name, err)
	}
	return os.WriteFile(filepath.Join(staging, name), binary, 0755)
}

func writeNATSFile(path string, contents []byte, mode os.FileMode) error {
	current, err := os.ReadFile(path)
	if err == nil && bytes.Equal(current, contents) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".nats-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(contents)
	if err := errors.Join(err, file.Chmod(mode), file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func natsConfigDir(path string, mode os.FileMode) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&^mode != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return fmt.Errorf("unsafe NATS configuration directory %s", path)
	}
	return nil
}

func configureNATS(cli string) ([]byte, error) {
	keys := filepath.Join(natsConfig, "keys")
	if err := natsConfigDir(natsConfig, 0755); err != nil {
		return nil, err
	}
	if err := natsConfigDir(keys, 0700); err != nil {
		return nil, err
	}
	public := map[string]string{}
	for _, profile := range natsProfiles {
		path := filepath.Join(keys, profile+".nk")
		if info, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			seed, err := natsCommand(5*time.Second, cli, "auth", "nkey", "gen", "user")
			if err != nil {
				return nil, fmt.Errorf("generate NKey for profile %s: %w", profile, err)
			}
			if err := writeNATSFile(path, seed, 0600); err != nil {
				return nil, err
			}
		} else if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Uid != 0 {
			return nil, fmt.Errorf("NKey for profile %s must be a root-owned regular file with mode 0600", profile)
		}
		key, err := natsCommand(5*time.Second, cli, "auth", "nkey", "show", path)
		if err != nil || !natsPublicKey.Match(bytes.TrimSpace(key)) {
			return nil, fmt.Errorf("invalid NKey for profile %s", profile)
		}
		public[profile] = strings.TrimSpace(string(key))
	}
	var config bytes.Buffer
	if err := natsTemplate.Execute(&config, public); err != nil {
		return nil, err
	}
	return config.Bytes(), nil
}

func provisionNATS(stderr io.Writer) error {
	if err := natsSupported(); err != nil {
		return err
	}
	if err := natsStatus().checkUnit(); err != nil {
		return err
	}
	if _, err := natsCommand(5*time.Second, "/usr/bin/id", "-u", "lumiqo-nats"); err != nil {
		if _, err := natsCommand(30*time.Second, "/usr/sbin/useradd", "--system", "--user-group",
			"--home-dir", "/var/lib/lumiqo-nats", "--shell", "/usr/sbin/nologin", "lumiqo-nats"); err != nil {
			return fmt.Errorf("create NATS system user: %w", err)
		}
	}
	if err := checkNATSLinks(); err != nil {
		return err
	}
	release, err := stageNATSRelease()
	if err != nil {
		return err
	}
	config, err := configureNATS(filepath.Join(release, "nats"))
	if err != nil {
		return err
	}
	for name, contents := range map[string]string{
		"limits.conf":  "max_file_store: 2147483648\nmax_memory_store: 134217728\n",
		"streams.json": defaultNATSStreams,
	} {
		path := filepath.Join(natsConfig, name)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err := writeNATSFile(path, []byte(contents), 0644); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	if err := validateNATSConfig(filepath.Join(release, "nats-server"), config); err != nil {
		return err
	}
	streams, err := loadNATSStreams()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(natsUnitPath), 0755); err != nil {
		return err
	}
	if err := publishNATSRelease(release); err != nil {
		return err
	}
	if err := writeNATSFile(natsConfig+"/nats.conf", config, 0644); err != nil {
		return err
	}
	if err := writeNATSFile(natsUnitPath, []byte(natsUnitContents), 0644); err != nil {
		return err
	}
	if _, err := natsCommand(30*time.Second, "/usr/bin/systemctl", "daemon-reload"); err != nil {
		return err
	}
	marker := natsRoot + "/.initialized"
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		status := natsStatus()
		if status.Desired == "disabled" {
			if _, err := natsSystemctl("enable"); err != nil {
				return err
			}
		}
		if err := writeNATSFile(marker, []byte("initialized\n"), 0644); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return convergeNATS(config, streams, stderr)
}

func validateNATSConfig(server string, config []byte) error {
	file, err := os.CreateTemp(natsConfig, ".validate-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(config)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, server, "-t", "-c", file.Name()).CombinedOutput()
	if err != nil {
		return fmt.Errorf("invalid NATS configuration: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func convergeNATS(config []byte, streams []natsStream, stderr io.Writer) error {
	status := natsStatus()
	switch status.Desired {
	case "disabled", "masked", "masked-runtime":
		if status.State != "inactive" {
			_, err := natsSystemctl("stop")
			return err
		}
		return nil
	case "enabled":
	default:
		return fmt.Errorf("cannot determine NATS enablement (%s)", status.Desired)
	}

	limits, err := os.ReadFile(natsConfig + "/limits.conf")
	if err != nil {
		return err
	}
	revision := fmt.Sprintf("%x\n", sha256.Sum256(bytes.Join([][]byte{
		[]byte(natsReleaseID()), config, limits, []byte(natsUnitContents),
	}, []byte{0})))
	running := natsRoot + "/.running-revision"
	last, _ := os.ReadFile(running)
	if status.State != "active" || string(last) != revision {
		if _, err := natsSystemctl("restart"); err != nil {
			return err
		}
	}
	if err := initializeNATSStreams(streams, stderr); err != nil {
		return err
	}
	return writeNATSFile(running, []byte(revision), 0644)
}

func runNATSService(args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, err := fmt.Fprintln(stdout, "Usage: lumiqo-manager service {enable|disable|status} nats")
		return err
	}
	if len(args) != 2 || args[1] != "nats" {
		return errors.New("expected service {enable|disable|status} nats")
	}
	switch args[0] {
	case "status":
		return json.NewEncoder(stdout).Encode(natsStatus())
	case "enable", "disable":
	default:
		return fmt.Errorf("unknown NATS service action %q", args[0])
	}
	if os.Geteuid() != 0 {
		return errors.New("NATS service changes require root")
	}
	_, err := withComponentHistory(componentHistoryPath, func(_ installedComponents, _ func() error) (struct{}, error) {
		var result struct{}
		if _, err := os.Stat(natsRoot + "/.initialized"); err != nil {
			return result, errors.New("install NATS with lumiqo-manager install nats first")
		}
		if err := natsStatus().checkUnit(); err != nil {
			return result, err
		}
		if args[0] == "disable" {
			_, err := natsSystemctl("disable", "--now")
			return result, err
		}
		if _, err := natsSystemctl("enable"); err != nil {
			return result, err
		}
		return result, provisionNATS(stderr)
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(natsStatus())
}
