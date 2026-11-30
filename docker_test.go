package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func healthyDockerState() dockerState {
	s := dockerState{packages: map[string]string{}, report: dockerReport{Source: "docker-apt", Conflicts: []string{}, RepositoryReady: true, ServiceReady: true, UserReady: true, ComposeReady: true, BuildxReady: true}}
	for _, pkg := range dockerPackages {
		s.packages[pkg] = "1.0"
	}
	return s
}

func TestDockerPolicy(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		mutate                     func(*dockerState)
		selected, restore, history bool
		action                     string
	}{
		{name: "healthy is not upgraded", action: "none"},
		{name: "restore does not upgrade healthy", restore: true, history: true, action: "none"},
		{name: "explicit install upgrades", selected: true, action: "update"},
		{name: "stopped daemon repaired", mutate: func(s *dockerState) { s.report.ServiceReady = false }, action: "repair"},
		{name: "user cannot connect", mutate: func(s *dockerState) { s.report.UserReady = false }, action: "repair"},
		{name: "missing plugin repaired", mutate: func(s *dockerState) { delete(s.packages, "docker-compose-plugin") }, action: "repair"},
		{name: "repository repaired", mutate: func(s *dockerState) { s.report.RepositoryReady = false }, action: "repair"},
		{name: "foreign install blocked", mutate: func(s *dockerState) {
			s.report.Source = "external"
			s.report.Conflicts = []string{"Docker Snap is installed"}
		}, action: "blocked"},
		{name: "unsupported host blocked", mutate: func(s *dockerState) { s.problem = "unsupported host" }, action: "blocked"},
		{name: "absent unsupported host blocked", mutate: func(s *dockerState) {
			*s = dockerState{packages: map[string]string{}, report: dockerReport{Source: "absent"}, problem: "unsupported host"}
		}, action: "blocked"},
		{name: "absent installed by default", mutate: func(s *dockerState) {
			*s = dockerState{packages: map[string]string{}, report: dockerReport{Source: "absent"}}
		}, action: "install"},
		{name: "removed required reinstalled", history: true, mutate: func(s *dockerState) {
			*s = dockerState{packages: map[string]string{}, report: dockerReport{Source: "absent"}}
		}, action: "install"},
		{name: "restore previously installed", history: true, restore: true, mutate: func(s *dockerState) {
			*s = dockerState{packages: map[string]string{}, report: dockerReport{Source: "absent"}}
		}, action: "install"},
		{name: "restore installs never installed", restore: true, mutate: func(s *dockerState) {
			*s = dockerState{packages: map[string]string{}, report: dockerReport{Source: "absent"}}
		}, action: "install"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := healthyDockerState()
			if tc.mutate != nil {
				tc.mutate(&s)
			}
			c := dockerComponent(s, tc.selected, nil, io.Discard)
			history := installedComponents{"docker": tc.history}
			report := planComponents([]component{c}, history, tc.restore)
			if report.Components[0].Action != tc.action {
				t.Fatalf("got %+v, want %s", report.Components[0], tc.action)
			}
			if tc.action == "blocked" {
				c.install = func() error { t.Fatal("blocked installation executed"); return nil }
				if _, err := applyComponents(report, []component{c}, history, func() error { t.Fatal("blocked installation recorded"); return nil }); err == nil {
					t.Fatal("expected blocked error")
				}
			}
		})
	}
}

func TestDockerRepository(t *testing.T) {
	release := []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n")
	for _, arch := range []string{"amd64", "arm64"} {
		repo, err := dockerRepository(release, arch)
		if err != nil || !strings.Contains(repo, "Architectures: "+arch+"\n") || !strings.Contains(repo, "Signed-By: "+dockerKeyring) {
			t.Fatalf("repo %q, error %v", repo, err)
		}
	}
	for _, tc := range []struct{ release, arch string }{
		{string(release), "bogus\nInjected: yes"},
		{"ID=linuxmint\nVERSION_ID=24.04\nVERSION_CODENAME=noble\n", "amd64"},
		{"ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=jammy\n", "amd64"},
	} {
		if _, err := dockerRepository([]byte(tc.release), tc.arch); err == nil {
			t.Fatalf("accepted %+v", tc)
		}
	}
}

// Execute the real installer against fake system commands and temporary sources.
// This exercises version preservation, explicit updates and failure propagation.
func TestDockerInstaller(t *testing.T) {
	for _, tc := range []struct {
		name, update string
		fail         bool
	}{
		{"repair", "false", false}, {"update", "true", false}, {"apt failure", "true", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			if err := os.Mkdir(bin, 0755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"install", "dirname", "mktemp", "rm", "grep", "chmod", "mv"} {
				path, err := exec.LookPath(name)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
					t.Fatal(err)
				}
			}
			scripts := map[string]string{
				"id":         "exit 0",
				"cat":        "echo systemd",
				"curl":       `while [ "$#" -gt 0 ]; do if [ "$1" = -o ]; then shift; printf '%s\n' '-----BEGIN PGP PUBLIC KEY BLOCK-----' > "$1"; exit 0; fi; shift; done; exit 1`,
				"dpkg-query": `if [ "$3" = docker-compose-plugin ]; then exit 1; fi; case "$2" in *Version*) printf 1.0;; *) printf installed;; esac`,
				"apt-get":    `printf '%s\n' "$*" >> "$LOG"; if [ "${FAIL_APT:-}" = yes ] && [ "$1" = install ]; then exit 42; fi`,
				"usermod":    `printf 'usermod %s\n' "$*" >> "$LOG"`,
				"systemctl":  `printf 'systemctl %s\n' "$*" >> "$LOG"`,
			}
			for name, script := range scripts {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nset -eu\n"+script+"\n"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			source := filepath.Join(dir, "sources", "docker.sources")
			key := filepath.Join(dir, "keys", "docker.asc")
			repo, err := dockerRepository([]byte("ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=noble"), "arm64")
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("/bin/bash", "-s", "--", key, source, repo, tc.update, "true")
			cmd.Env = []string{"PATH=" + bin, "LOG=" + filepath.Join(dir, "log")}
			if tc.fail {
				cmd.Env = append(cmd.Env, "FAIL_APT=yes")
			}
			cmd.Stdin = strings.NewReader(dockerInstaller)
			output, err := cmd.CombinedOutput()
			logBytes, _ := os.ReadFile(filepath.Join(dir, "log"))
			log := string(logBytes)
			if tc.fail {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
					t.Fatalf("expected apt failure: %v %s", err, output)
				}
				if strings.Contains(log, "usermod") || strings.Contains(log, "systemctl") {
					t.Fatalf("continued after apt failure: %s", log)
				}
				return
			}
			if err != nil {
				t.Fatalf("installer: %v %s", err, output)
			}
			if !strings.Contains(log, "--reinstall") {
				t.Fatalf("missing reinstallation: %s", log)
			}
			for _, pkg := range dockerPackages {
				expected := pkg + "/noble"
				if tc.update == "false" && pkg != "docker-compose-plugin" {
					expected = pkg + "=1.0"
				}
				if !strings.Contains(log, expected) {
					t.Fatalf("missing %s in %s", expected, log)
				}
			}
			if !strings.Contains(log, "usermod -aG docker lumiqo") || !strings.Contains(log, "systemctl enable --now docker.service") {
				t.Fatalf("missing activation: %s", log)
			}
			data, err := os.ReadFile(source)
			if err != nil || string(data) != repo {
				t.Fatalf("repository %q %v", data, err)
			}
		})
	}
}

func TestDockerDetectsOnlyLocalIntegration(t *testing.T) {
	for _, tc := range []struct {
		name, fixture, contents, packageName, server string
		blocked                                      bool
	}{
		{name: "Desktop on Windows only", fixture: "/mnt/c/Program Files/Docker/Docker/resources/bin/docker.exe", contents: "Windows binary"},
		{name: "unrelated Desktop shared mount", fixture: "/proc/self/mountinfo", contents: "42 1 0:1 / /mnt/wsl/docker-desktop rw - tmpfs tmpfs rw"},
		{name: "Desktop injected CLI", fixture: "/usr/bin/docker", contents: "symlink", blocked: true},
		{name: "Desktop socket mount", fixture: "/proc/self/mountinfo", contents: "42 1 0:1 /docker-desktop/shared-sockets /run/docker.sock rw - tmpfs tmpfs rw", blocked: true},
		{name: "Desktop server", packageName: "docker-ce", server: "Docker Desktop", blocked: true},
		{name: "Ubuntu package", packageName: "docker.io", blocked: true},
		{name: "Snap", fixture: "/snap/docker/current", contents: "installed", blocked: true},
		{name: "unmanaged binary", fixture: "/usr/local/bin/docker", contents: "binary", blocked: true},
		{name: "legacy apt source", fixture: "/etc/apt/sources.list.d/docker.list", contents: "deb https://download.docker.com/linux/ubuntu noble stable", blocked: true},
		{name: "commented apt source", fixture: "/etc/apt/sources.list.d/docker.list", contents: "# deb https://download.docker.com/linux/ubuntu noble stable"},
		{name: "healthy official packages", packageName: "all", server: "Ubuntu 24.04"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(path, contents string) {
				t.Helper()
				path = filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			}
			write("/etc/os-release", "ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=noble")
			repo, _ := dockerRepository([]byte("ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=noble"), "amd64")
			write(dockerSource, repo)
			write(dockerKeyring, "key")
			if tc.fixture != "" {
				if tc.contents == "symlink" {
					if err := os.MkdirAll(filepath.Join(root, "/usr/bin"), 0755); err != nil {
						t.Fatal(err)
					}
					// The target is absent, as when Desktop has stopped but integration remains.
					if err := os.Symlink("/mnt/wsl/docker-desktop/cli-tools/usr/bin/docker", filepath.Join(root, tc.fixture)); err != nil {
						t.Fatal(err)
					}
				} else {
					write(tc.fixture, tc.contents)
				}
			}
			check := func(name string, args ...string) ([]byte, error) {
				switch name {
				case "dpkg-query":
					if tc.packageName == "all" {
						var out strings.Builder
						for _, pkg := range dockerPackages {
							out.WriteString(pkg + "\tinstalled\t1.0\n")
						}
						return []byte(out.String()), nil
					}
					if tc.packageName != "" {
						return []byte(tc.packageName + "\tinstalled\t1.0\n"), nil
					}
					return nil, nil
				case "dpkg":
					return []byte("amd64"), nil
				case "systemctl":
					return []byte("enabled"), nil
				case "id":
					return []byte("lumiqo docker"), nil
				default:
					t.Fatalf("unexpected probe %s %v", name, args)
					return nil, nil
				}
			}
			userCheck := func(args ...string) ([]byte, error) { return []byte(tc.server), nil }
			s := collectDockerStateAt(root, check, userCheck)
			if got := len(s.report.Conflicts) > 0; got != tc.blocked {
				t.Fatalf("blocked=%v, want %v: %+v", got, tc.blocked, s)
			}
			if tc.packageName == "all" && !dockerComponent(s, false, nil, io.Discard).ready {
				t.Fatalf("healthy official installation not ready: %+v", s)
			}
		})
	}
}
