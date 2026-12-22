package main

import (
	_ "embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Ubuntu 24.04 ships Git 2.43. The hooks that Lumiqot defines in the Git
// configuration (hook.NAME.event and hook.NAME.command) need 2.54, and older
// versions ignore them silently.
const (
	gitMinimumMajor = 2
	gitMinimumMinor = 54
	gitKeyring      = "/etc/apt/keyrings/git-core-ppa.asc"
	gitSource       = "/etc/apt/sources.list.d/git-core-ppa.sources"
)

// The PPA's signing key, F911AB184317630C59970973E363C90F8F1B6217, as
// published by Launchpad for ~git-core/ppa.
//
//go:embed git-core-ppa.asc
var gitKey string

const gitSourceContents = "Types: deb\nURIs: https://ppa.launchpadcontent.net/git-core/ppa/ubuntu\nSuites: noble\nComponents: main\nSigned-By: " + gitKeyring + "\n"

// gitVersionSupported parses the output of git --version.
func gitVersionSupported(output string) bool {
	fields := strings.Fields(output)
	if len(fields) < 3 || fields[0] != "git" || fields[1] != "version" {
		return false
	}
	parts := strings.SplitN(fields[2], ".", 3)
	if len(parts) < 2 {
		return false
	}
	major, majorErr := strconv.Atoi(parts[0])
	minor, minorErr := strconv.Atoi(parts[1])
	return majorErr == nil && minorErr == nil &&
		(major > gitMinimumMajor || major == gitMinimumMajor && minor >= gitMinimumMinor)
}

func gitReady() bool {
	for path, contents := range map[string]string{gitKeyring: gitKey, gitSource: gitSourceContents} {
		if current, err := os.ReadFile(path); err != nil || string(current) != contents {
			return false
		}
	}
	// Check the apt-managed binary. A per-user override does not satisfy setup.
	output, err := probe("/usr/bin/git", "--version")
	return err == nil && gitVersionSupported(string(output))
}

// installGit installs or updates Git from the Git maintainers' Ubuntu PPA.
// Unattended upgrades do not cover the PPA, so every apply also updates it.
func installGit(stdin io.Reader, stderr io.Writer) error {
	const script = `
set -eu
umask 022
keyring=$1
source=$2
key=$3
contents=$4
install -d -m 0755 "$(dirname "$keyring")" "$(dirname "$source")"
key_tmp=
source_tmp=
trap 'rm -f -- "$key_tmp" "$source_tmp"' EXIT
key_tmp=$(mktemp "${keyring}.XXXXXX")
source_tmp=$(mktemp "${source}.XXXXXX")
printf '%s' "$key" > "$key_tmp"
printf '%s' "$contents" > "$source_tmp"
chmod 0644 "$key_tmp" "$source_tmp"
mv -fT "$key_tmp" "$keyring"
mv -fT "$source_tmp" "$source"
# Refresh only this source; the other package indexes stay in place.
apt-get update -o APT::Update::Error-Mode=any -o Dir::Etc::sourcelist="$source" \
    -o Dir::Etc::sourceparts=- -o APT::Get::List-Cleanup=0
apt-get install -y --no-remove -- git
`
	ready := gitReady()
	command := "/bin/sh"
	args := []string{"-c", script, "sh", gitKeyring, gitSource, gitKey, gitSourceContents}
	if os.Geteuid() != 0 {
		args = append([]string{command}, args...)
		command = "sudo"
	}
	err := interactive(stdin, stderr, stderr, command, args...)
	if gitReady() {
		if err != nil && ready {
			// An unreachable PPA must not block the rest of reconciliation.
			fmt.Fprintf(stderr, "git: update from %s failed, keeping the installed version: %v\n", filepath.Base(gitSource), err)
			return nil
		}
		if err == nil {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("install Git from the git-core PPA: %w", err)
	}
	return fmt.Errorf("Git installation is older than %d.%d", gitMinimumMajor, gitMinimumMinor)
}
