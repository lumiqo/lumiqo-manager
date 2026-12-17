package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Codex installs itself in the service user's home: each release unpacked in
// ~/.codex/packages/standalone/releases/VERSION-TARGET, a current link to the
// selected release and ~/.local/bin/codex linked through it, the layout of
// the official standalone installer. Manager installs the locked release when
// the command is missing or broken; afterwards Codex's own update flow
// replaces it, so any working version is ready.
const (
	codexLink          = serviceLocalBin + "/codex"
	codexStandalone    = serviceHome + "/.codex/packages/standalone"
	codexReleaseSource = "https://github.com/openai/codex/releases/download/rust-v"
)

var codexTargetVersion = lockedVersion("codex")

var codexTargets = map[string]string{"amd64": "x86_64-unknown-linux-musl", "arm64": "aarch64-unknown-linux-musl"}

func codexAsset() (url, digest, target string, err error) {
	var entry struct {
		Assets map[string]struct{ URL, SHA256 string }
	}
	if err := json.Unmarshal(managedVersionLock["codex"], &entry); err != nil {
		return "", "", "", err
	}
	asset, target := entry.Assets[runtime.GOARCH], codexTargets[runtime.GOARCH]
	if target == "" || asset.URL != codexReleaseSource+codexTargetVersion+"/codex-package-"+target+".tar.gz" || len(asset.SHA256) != 64 {
		return "", "", "", fmt.Errorf("missing locked Codex artifact on %s", runtime.GOARCH)
	}
	return asset.URL, asset.SHA256, target, nil
}

// codexVersion runs codex --version as the service user with a clean
// environment and returns the reported version.
func codexVersion(path string) (string, bool) {
	cmd := asServiceUser("/usr/bin/timeout", "-k", "2s", "20s", "/usr/bin/env", "-i", "HOME="+serviceHome,
		"PATH=/usr/bin:/bin", "LANG=C.UTF-8", path, "--version")
	output, err := cmd.Output()
	if err != nil {
		return "", false
	}
	name, version, _ := strings.Cut(strings.TrimSpace(string(output)), " ")
	return version, name == "codex-cli" && version != ""
}

func inspectCodex(stderr io.Writer) component {
	return inspectCodexAt(codexLink, codexStandalone, stderr)
}

func inspectCodexAt(link, standalone string, stderr io.Writer) component {
	c := component{name: "codex", policy: "required", targetVersion: codexTargetVersion}
	info, err := os.Lstat(link)
	c.present = err == nil
	if c.present {
		c.currentVersion, c.ready = codexVersion(link)
		if !c.ready {
			c.action = "repair"
			// Replace only a standalone installation, never another program.
			target, err := os.Readlink(link)
			if info.Mode()&os.ModeSymlink == 0 || err != nil || !strings.HasPrefix(target, standalone+"/") {
				c.conflicts = []string{"move the unmanaged entry at " + link + " aside and retry"}
			}
		}
	}
	c.install = func() error { return installCodex(link, standalone, stderr) }
	return c
}

func installCodex(link, standalone string, stderr io.Writer) error {
	url, digest, target, err := codexAsset()
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "lumiqo-codex-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	archive := filepath.Join(scratch, "codex-package.tar.gz")
	if err := downloadVerified("Codex", url, digest, archive, stderr); err != nil {
		return err
	}
	// The service user unpacks the verified archive into its own home, under
	// the lock the official installer takes, and checks the release before
	// selecting it.
	if err := errors.Join(os.Chmod(archive, 0644), os.Chmod(scratch, 0755)); err != nil {
		return err
	}
	place := asServiceUser("/bin/sh", "-ec", `
archive=$1 root=$2 link=$3 version=$4 name=$4-$5 home=$6
releases=$root/releases
mkdir -p -- "$releases" "$(dirname -- "$link")"
exec 9>"$root/install.lock"
flock 9
stage=$releases/.staging.$name.$$
trap 'rm -rf -- "$stage"' EXIT
rm -rf -- "$stage"
mkdir -- "$stage"
tar -xzf "$archive" -C "$stage"
ln -sfn bin/codex "$stage/codex"
[ "$(env -i HOME="$home" PATH=/usr/bin:/bin LANG=C.UTF-8 "$stage/bin/codex" --version)" = "codex-cli $version" ]
rm -rf -- "$releases/$name"
mv -T -- "$stage" "$releases/$name"
ln -sfn -- "$releases/$name" "$root/.current.$$"
mv -Tf -- "$root/.current.$$" "$root/current"
ln -sfn -- "$root/current/bin/codex" "$(dirname -- "$link")/.codex.$$"
mv -Tf -- "$(dirname -- "$link")/.codex.$$" "$link"
`, "sh", archive, standalone, link, codexTargetVersion, target, serviceHome)
	place.Stdout, place.Stderr = stderr, stderr
	if err := place.Run(); err != nil {
		return fmt.Errorf("install Codex: %w", err)
	}
	if _, ok := codexVersion(link); !ok {
		return errors.New("installed Codex does not start")
	}
	return nil
}
