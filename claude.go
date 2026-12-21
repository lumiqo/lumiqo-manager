package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Claude Code installs itself in the service user's home: the release binary
// in ~/.local/share/claude/versions/VERSION and ~/.local/bin/claude linked to
// it, the layout of the official native installer. Manager installs the
// locked release when the command is missing or broken; afterwards Claude
// Code updates itself in place, so any working version is ready.
const (
	serviceHome         = "/home/lumiqo"
	serviceLocalBin     = serviceHome + "/.local/bin"
	claudeLink          = serviceLocalBin + "/claude"
	claudeVersions      = serviceHome + "/.local/share/claude/versions"
	claudeReleaseSource = "https://storage.googleapis.com/claude-code-dist-86c565f3-f756-42ad-8dfa-d59b1c096819/claude-code-releases/"
)

var claudeTargetVersion = lockedVersion("claude")

func claudeAsset() (url, digest string, err error) {
	var entry struct {
		Assets map[string]struct{ URL, SHA256 string }
	}
	if err := json.Unmarshal(managedVersionLock["claude"], &entry); err != nil {
		return "", "", err
	}
	asset := entry.Assets[runtime.GOARCH]
	if !strings.HasPrefix(asset.URL, claudeReleaseSource+claudeTargetVersion+"/") || len(asset.SHA256) != 64 {
		return "", "", fmt.Errorf("missing locked Claude Code artifact on %s", runtime.GOARCH)
	}
	return asset.URL, asset.SHA256, nil
}

// asServiceUser runs argv as the service user when Manager runs as root.
func asServiceUser(args ...string) *exec.Cmd {
	if os.Geteuid() == 0 {
		args = append([]string{"/usr/sbin/runuser", "-u", piServiceUser, "--"}, args...)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = "/"
	return cmd
}

// claudeVersion runs claude --version as the service user with a clean
// environment and returns the reported version.
func claudeVersion(path string) (string, bool) {
	cmd := asServiceUser("/usr/bin/timeout", "-k", "2s", "20s", "/usr/bin/env", "-i", "HOME="+serviceHome,
		"PATH=/usr/bin:/bin", "LANG=C.UTF-8", "DISABLE_AUTOUPDATER=1", path, "--version")
	output, err := cmd.Output()
	if err != nil {
		return "", false
	}
	version, rest, _ := strings.Cut(strings.TrimSpace(string(output)), " ")
	return version, version != "" && strings.Contains(rest, "Claude Code")
}

func inspectClaude(stderr io.Writer) component {
	return inspectClaudeAt(claudeLink, claudeVersions, stderr)
}

func inspectClaudeAt(link, versions string, stderr io.Writer) component {
	c := component{name: "claude", policy: "required", targetVersion: claudeTargetVersion}
	info, err := os.Lstat(link)
	c.present = err == nil
	if c.present {
		c.currentVersion, c.ready = claudeVersion(link)
		if !c.ready {
			c.action = "repair"
			// Replace only an installation in the native layout, never another program.
			target, err := os.Readlink(link)
			if info.Mode()&os.ModeSymlink == 0 || err != nil || filepath.Dir(target) != versions {
				c.conflicts = []string{"move the unmanaged entry at " + link + " aside and retry"}
			}
		}
	}
	c.install = func() error { return installClaude(link, versions, stderr) }
	return c
}

func installClaude(link, versions string, stderr io.Writer) error {
	url, digest, err := claudeAsset()
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "lumiqo-claude-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	binary := filepath.Join(scratch, "claude")
	if err := downloadVerified("Claude Code", url, digest, binary, stderr); err != nil {
		return err
	}
	// The service user copies the verified binary into its own home.
	if err := errors.Join(os.Chmod(binary, 0755), os.Chmod(scratch, 0755)); err != nil {
		return err
	}
	if version, ok := claudeVersion(binary); !ok || version != claudeTargetVersion {
		return fmt.Errorf("Claude Code smoke check failed (got %q)", version)
	}
	place := asServiceUser("/bin/sh", "-ec", `
release="$2/$4"
mkdir -p -- "$2" "$(dirname -- "$3")"
install -m 0755 -- "$1" "$release.tmp"
mv -f -- "$release.tmp" "$release"
ln -sfn -- "$release" "$3.tmp"
mv -Tf -- "$3.tmp" "$3"
`, "sh", binary, versions, link, claudeTargetVersion)
	place.Stdout, place.Stderr = stderr, stderr
	if err := place.Run(); err != nil {
		return fmt.Errorf("install Claude Code: %w", err)
	}
	if _, ok := claudeVersion(link); !ok {
		return errors.New("installed Claude Code does not start")
	}
	return nil
}

// downloadVerified downloads url to path and checks its locked SHA-256.
func downloadVerified(label, url, digest, path string, stderr io.Writer) error {
	download := exec.Command("/usr/bin/curl", "--fail", "--silent", "--show-error", "--location", "--proto", "=https",
		"--retry", "2", "--connect-timeout", "15", "--max-time", "900", "--output", path, url)
	download.Stderr = stderr
	if err := download.Run(); err != nil {
		return fmt.Errorf("download %s: %w", label, err)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != digest {
		return fmt.Errorf("SHA-256 mismatch for %s", label)
	}
	return nil
}

// The managed block puts ~/.local/bin, where Claude Code, Codex and the
// Lumiqot helpers live, on PATH for login shells and for non-interactive bash
// (it precedes the interactive guard of the default .bashrc).
const (
	localBinBegin = "# >>> lumiqo-manager: ~/.local/bin >>>"
	localBinBlock = localBinBegin + `
case ":$PATH:" in
    *":$HOME/.local/bin:"*) ;;
    *) PATH="$HOME/.local/bin:$PATH"; export PATH ;;
esac
# <<< lumiqo-manager: ~/.local/bin <<<
`
)

// Sort after Ubuntu's 99-environment.conf, which resets PATH.
const localBinEnv = "PATH=${HOME}/.local/bin:${PATH}\n"

func inspectLocalBin(stderr io.Writer) component {
	c := inspectLocalBinAt(serviceHome, stderr)
	install := c.install
	c.install = func() error {
		if err := install(); err != nil {
			return err
		}
		return asServiceUser("/bin/sh", "-ec", `
export XDG_RUNTIME_DIR=/run/user/$(id -u)
if [ -S "$XDG_RUNTIME_DIR/bus" ]; then
    exec /usr/bin/systemctl --user daemon-reload
fi`).Run()
	}
	return c
}

func inspectLocalBinAt(home string, stderr io.Writer) component {
	dir := filepath.Join(home, ".local/bin")
	files := []string{home + "/.bashrc", home + "/.profile"}
	envFile := filepath.Join(home, ".config/environment.d/99-lumiqo-manager.conf")
	info, err := os.Stat(dir)
	c := component{name: "local-bin-path", policy: "required", present: err == nil && info.IsDir()}
	data, err := os.ReadFile(envFile)
	c.ready = c.present && err == nil && string(data) == localBinEnv
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(data), localBinBegin) {
			c.ready = false
		}
	}
	c.install = func() error {
		cmd := asServiceUser(append([]string{"/bin/sh", "-ec", `
dir=$1
block=$2
envFile=$3
envContent=$4
shift 4
mkdir -p -- "$dir" "${envFile%/*}"
tmp=$(mktemp "$envFile.XXXXXX")
printf '%s' "$envContent" > "$tmp"
chmod 0644 "$tmp"
mv -fT -- "$tmp" "$envFile"
for file; do
    if [ -f "$file" ] && grep -qF -- "$(printf '%s\n' "$block" | head -n 1)" "$file"; then
        continue
    fi
    tmp=$(mktemp "$file.XXXXXX")
    { printf '%s\n' "$block"; [ ! -f "$file" ] || cat -- "$file"; } > "$tmp"
    if [ -f "$file" ]; then chmod --reference="$file" -- "$tmp"; else chmod 0644 -- "$tmp"; fi
    mv -f -- "$tmp" "$file"
done
`, "sh", dir, strings.TrimSuffix(localBinBlock, "\n"), envFile, localBinEnv}, files...)...)
		cmd.Stdout, cmd.Stderr = stderr, stderr
		return cmd.Run()
	}
	return c
}

func claudeLogin(stdin io.Reader, stdout, stderr io.Writer) error {
	if os.Geteuid() == 0 {
		return errors.New("run auth --login claude as the user who will use claude, without sudo")
	}
	path, err := exec.LookPath("claude")
	if err != nil {
		path = claudeLink
	}
	return interactive(stdin, stdout, stderr, path, "auth", "login")
}

// claudeAuthState asks Claude Code for its login state without refreshing.
func claudeAuthState() string {
	path, err := exec.LookPath("claude")
	if err != nil {
		if _, err := os.Stat(claudeLink); err != nil {
			return "missing"
		}
		path = claudeLink
	}
	cmd := exec.Command("/usr/bin/timeout", "20s", path, "auth", "status", "--json")
	output, err := cmd.Output()
	var status struct {
		LoggedIn bool `json:"loggedIn"`
	}
	if json.Unmarshal(output, &status) != nil {
		return "unverified"
	}
	if status.LoggedIn {
		return "signed_in"
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return "unverified"
		}
	}
	return "signed_out"
}
