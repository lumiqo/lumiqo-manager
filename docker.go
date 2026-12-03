package main

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const dockerKeyring = "/etc/apt/keyrings/docker.asc"
const dockerSource = "/etc/apt/sources.list.d/docker.sources"

var dockerPackages = []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"}
var dockerConflictingPackages = []string{"docker.io", "docker-compose", "docker-compose-v2", "docker-doc", "docker-buildx", "podman-docker", "containerd", "runc"}

//go:embed install-docker.sh
var dockerInstaller string

type dockerReport struct {
	Source          string   `json:"source"`
	Conflicts       []string `json:"conflicts"`
	RepositoryReady bool     `json:"repository_ready"`
	ServiceReady    bool     `json:"service_ready"`
	UserReady       bool     `json:"user_ready"`
	ComposeReady    bool     `json:"compose_ready"`
	BuildxReady     bool     `json:"buildx_ready"`
}

type dockerState struct {
	report   dockerReport
	packages map[string]string
	repo     string
	problem  string
}

func dockerRepository(release []byte, arch string) (string, error) {
	values := map[string]string{}
	for _, line := range strings.Split(string(release), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = strings.Trim(value, `"'`)
		}
	}
	// Match Manager's supported host contract; never guess a suite for derivatives.
	if values["ID"] != "ubuntu" || values["VERSION_ID"] != "24.04" || values["VERSION_CODENAME"] != "noble" {
		return "", fmt.Errorf("Docker installation requires Ubuntu 24.04 (noble)")
	}
	switch arch {
	case "amd64", "arm64":
	default:
		return "", fmt.Errorf("unsupported Docker architecture %q", arch)
	}
	return fmt.Sprintf("Types: deb\nURIs: https://download.docker.com/linux/ubuntu\nSuites: noble\nComponents: stable\nArchitectures: %s\nSigned-By: %s\n", arch, dockerKeyring), nil
}

// All health checks explicitly use the local socket and a fresh lumiqo session.
// Inherited contexts, DOCKER_HOST and per-user CLI plugins cannot satisfy them.
func dockerUserProbe(args ...string) ([]byte, error) {
	command := "/usr/bin/env"
	base := []string{"-i", "HOME=/home/lumiqo", "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "DOCKER_CONFIG=/var/empty/lumiqo-manager-docker", "/usr/bin/docker", "--host", "unix:///var/run/docker.sock"}
	if os.Geteuid() == 0 {
		command = "/usr/sbin/runuser"
		base = append([]string{"-u", "lumiqo", "--", "/usr/bin/env"}, base...)
	} else if os.Getuid() != lumiqoUID() {
		return nil, fmt.Errorf("Docker user health must be checked as root or lumiqo")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, command, append(base, args...)...).Output()
}

func lumiqoUID() int {
	out, err := probe("id", "-u", "lumiqo")
	if err != nil {
		return -1
	}
	var uid int
	if _, err := fmt.Sscanf(string(out), "%d", &uid); err != nil {
		return -1
	}
	return uid
}

func collectDockerState() dockerState {
	return collectDockerStateAt("", probe, dockerUserProbe)
}

func collectDockerStateAt(root string, check func(string, ...string) ([]byte, error), userCheck func(...string) ([]byte, error)) dockerState {
	local := func(path string) string { return filepath.Join(root, path) }
	s := dockerState{packages: map[string]string{}, report: dockerReport{Source: "absent", Conflicts: []string{}}}
	requested := append(append([]string{}, dockerPackages...), dockerConflictingPackages...)
	// dpkg-query exits 1 if any requested package is absent, but still returns the installed ones.
	out, err := check("dpkg-query", append([]string{"-W", "-f=${binary:Package}\t${db:Status-Status}\t${Version}\n"}, requested...)...)
	if err != nil {
		if code, ok := err.(*exec.ExitError); !ok || code.ExitCode() != 1 {
			s.problem = "cannot inspect Docker packages: " + err.Error()
		}
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) == 3 && fields[1] == "installed" {
			name, _, _ := strings.Cut(fields[0], ":")
			s.packages[name] = fields[2]
		}
	}
	for _, name := range dockerConflictingPackages {
		if s.packages[name] != "" {
			s.report.Conflicts = append(s.report.Conflicts, "conflicting package: "+name)
		}
	}
	if _, err := os.Stat(local("/snap/docker/current")); err == nil {
		s.report.Conflicts = append(s.report.Conflicts, "Docker Snap is installed")
	}
	// Do not introduce a second source with conflicting Signed-By settings.
	sources, _ := filepath.Glob(local("/etc/apt/sources.list.d/*"))
	sources = append(sources, local("/etc/apt/sources.list"))
	for _, path := range sources {
		if path == local(dockerSource) || !(strings.HasSuffix(path, ".list") || strings.HasSuffix(path, ".sources")) {
			continue
		}
		data, _ := os.ReadFile(path)
		for _, line := range strings.Split(string(data), "\n") {
			line, _, _ = strings.Cut(line, "#")
			if strings.Contains(line, "download.docker.com/linux/") {
				s.report.Conflicts = append(s.report.Conflicts, "consolidate existing Docker APT source into "+dockerSource+": "+path)
				break
			}
		}
	}
	// A Desktop installation elsewhere on Windows is deliberately not inspected.
	// Inspect only injected binaries/socket and mounts in this distribution.
	mounts, _ := os.ReadFile(local("/proc/self/mountinfo"))
	for _, line := range strings.Split(string(mounts), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 5 && (fields[4] == "/usr/bin/docker" || fields[4] == "/var/run/docker.sock" || fields[4] == "/run/docker.sock" || fields[4] == "/usr/libexec/docker/cli-plugins") && strings.Contains(strings.ToLower(line), "docker-desktop") {
			s.report.Conflicts = append(s.report.Conflicts, "Docker Desktop integration mount: "+fields[4])
		}
	}
	for _, path := range []string{"/usr/bin/docker", "/usr/local/bin/docker", "/usr/bin/dockerd", "/usr/local/bin/dockerd", "/var/run/docker.sock", "/usr/libexec/docker/cli-plugins"} {
		target, err := filepath.EvalSymlinks(local(path))
		if err != nil {
			target, _ = os.Readlink(local(path))
		}
		if strings.Contains(strings.ToLower(target), "docker-desktop") {
			s.report.Conflicts = append(s.report.Conflicts, "Docker Desktop integration: "+path)
		} else if _, err := os.Lstat(local(path)); err == nil && (strings.HasSuffix(path, "/docker") || strings.HasSuffix(path, "/dockerd")) {
			pkg := "docker-ce-cli"
			if strings.HasSuffix(path, "/dockerd") {
				pkg = "docker-ce"
			}
			if strings.HasPrefix(path, "/usr/local/") || s.packages[pkg] == "" {
				s.report.Conflicts = append(s.report.Conflicts, "unmanaged Docker executable: "+path)
			}
		}
	}
	release, _ := os.ReadFile(local("/etc/os-release"))
	arch, archErr := check("dpkg", "--print-architecture")
	s.repo, err = dockerRepository(release, strings.TrimSpace(string(arch)))
	if err != nil {
		s.problem = err.Error()
	}
	if archErr != nil {
		s.problem = "cannot determine Docker architecture: " + archErr.Error()
	}
	source, _ := os.ReadFile(local(dockerSource))
	key, keyErr := os.Stat(local(dockerKeyring))
	s.report.RepositoryReady = s.repo != "" && string(source) == s.repo && keyErr == nil && key.Mode().IsRegular() && key.Size() > 0 && key.Mode().Perm()&0004 != 0
	if s.packages["docker-ce"] != "" || s.packages["docker-ce-cli"] != "" || s.packages["containerd.io"] != "" {
		s.report.Source = "docker-apt"
	}
	if len(s.report.Conflicts) > 0 {
		s.report.Source = "external"
		return s
	}
	if s.report.Source == "docker-apt" {
		_, activeErr := check("systemctl", "is-active", "--quiet", "docker.service")
		enabled, enabledErr := check("systemctl", "is-enabled", "docker.service")
		s.report.ServiceReady = activeErr == nil && enabledErr == nil && strings.TrimSpace(string(enabled)) == "enabled"
		if info, err := userCheck("info", "--format", "{{.OperatingSystem}}"); err == nil {
			if strings.Contains(strings.ToLower(string(info)), "docker desktop") {
				s.report.Source = "external"
				s.report.Conflicts = append(s.report.Conflicts, "local Docker socket connects to Docker Desktop")
				return s
			}
			s.report.UserReady = true
		}
		groups, groupErr := check("id", "-nG", "lumiqo")
		s.report.UserReady = s.report.UserReady && groupErr == nil && containsDockerGroup(string(groups))
		_, err = userCheck("compose", "version")
		s.report.ComposeReady = err == nil
		_, err = userCheck("buildx", "version")
		s.report.BuildxReady = err == nil
	}
	return s
}

func containsDockerGroup(groups string) bool {
	for _, group := range strings.Fields(groups) {
		if group == "docker" {
			return true
		}
	}
	return false
}

func dockerComponent(s dockerState, selected bool, stdin io.Reader, stderr io.Writer) component {
	missing := []string{}
	for _, pkg := range dockerPackages {
		if s.packages[pkg] == "" {
			missing = append(missing, pkg)
		}
	}
	present := s.report.Source != "absent"
	// Partial official installs (including plugins) must be repaired too.
	for _, pkg := range dockerPackages {
		present = present || s.packages[pkg] != ""
	}
	ready := present && len(missing) == 0 && s.report.RepositoryReady && s.report.ServiceReady && s.report.UserReady && s.report.ComposeReady && s.report.BuildxReady
	c := component{name: "docker", policy: "required", selected: selected, present: present, ready: ready, missingPackages: missing, currentVersion: s.packages["docker-ce"], docker: &s.report}
	switch {
	case len(s.report.Conflicts) > 0 || s.problem != "":
		if s.problem != "" {
			c.docker.Conflicts = append(c.docker.Conflicts, s.problem)
		}
		c.conflicts = c.docker.Conflicts
		c.ready = false
		c.action = "blocked"
	case selected && ready:
		c.action = "update"
	case present && !ready:
		c.action = "repair"
	}
	c.install = func() error { return installDocker(selected, stdin, stderr) }
	return c
}

func inspectDocker(selected bool, stdin io.Reader, stderr io.Writer) component {
	return dockerComponent(collectDockerState(), selected, stdin, stderr)
}

func installDocker(update bool, stdin io.Reader, stderr io.Writer) error {
	// Recheck under the reconcile lock immediately before any changes.
	s := collectDockerState()
	if len(s.report.Conflicts) > 0 {
		return fmt.Errorf("Docker migration required: %s", strings.Join(s.report.Conflicts, "; "))
	}
	if s.problem != "" {
		return fmt.Errorf("%s", s.problem)
	}
	reinstall := !update && (!s.report.UserReady || !s.report.ComposeReady || !s.report.BuildxReady)
	cmd := exec.Command("/bin/bash", "-s", "--", dockerKeyring, dockerSource, s.repo, fmt.Sprint(update), fmt.Sprint(reinstall))
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", "DEBIAN_FRONTEND=noninteractive"}
	cmd.Stdin = strings.NewReader(dockerInstaller)
	cmd.Stdout, cmd.Stderr = stderr, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("install Docker from download.docker.com: %w", err)
	}
	if c := inspectDocker(false, stdin, stderr); !c.ready {
		return fmt.Errorf("Docker installation is incomplete: %+v", *c.docker)
	}
	return nil
}
