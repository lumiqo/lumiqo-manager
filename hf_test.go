package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHFHealth(t *testing.T) {
	root := t.TempDir()
	release := filepath.Join(root, "versions", hfRevision()+"-test")
	if err := os.MkdirAll(filepath.Join(release, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(release, ".complete"), "")
	write(filepath.Join(release, "bin/hf"), "#!/bin/sh\n[ \"$*\" = \"version --json\" ] || exit 1\n[ -z \"${PYTHONPATH:-}\" ] || exit 2\nprintf '{\"version\":\""+lockedVersion("hf")+"\"}\\n'\n")
	if err := os.Symlink("versions/"+filepath.Base(release), filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "hf")
	if err := os.Symlink(filepath.Join(root, "current/bin/hf"), link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PYTHONPATH", "/untrusted/project")
	if version, ready := hfHealth(root, link); !ready || version != lockedVersion("hf") {
		t.Fatalf("healthy hf: version=%q ready=%v", version, ready)
	}
	write(filepath.Join(release, "bin/hf"), "#!/bin/sh\nexit 1\n")
	if _, ready := hfHealth(root, link); ready {
		t.Fatal("broken venv was accepted")
	}
	write(filepath.Join(release, "bin/hf"), "#!/bin/sh\nprintf '{\"version\":\""+lockedVersion("hf")+"\"}\\n'\n")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	write(link, "#!/bin/sh\nprintf 'unmanaged\\n'\n")
	if _, ready := hfHealth(root, link); ready {
		t.Fatal("unmanaged public command was accepted")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "current/bin/hf"), link); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(release, ".complete")); err != nil {
		t.Fatal(err)
	}
	if _, ready := hfHealth(root, link); ready {
		t.Fatal("incomplete payload was accepted")
	}
}

func TestHFFailurePreservesCurrent(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "download failure", true: "unmanaged command"}[conflict], func(t *testing.T) {
			root := t.TempDir()
			old := filepath.Join(root, "versions/old")
			if err := os.MkdirAll(old, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("versions/old", filepath.Join(root, "current")); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "curl"), []byte("#!/bin/sh\necho download-failed >&2\nexit 42\n"), 0755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(root, "hf")
			if conflict {
				if err := os.WriteFile(link, []byte("existing CLI"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			inputs := t.TempDir()
			if err := os.WriteFile(filepath.Join(inputs, "versions.json"), []byte(hfVersions), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-s", "--", root, inputs, "test-revision", "amd64", link)
			cmd.Stdin = strings.NewReader(hfInstaller)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			output, err := cmd.CombinedOutput()
			want := "download-failed"
			if conflict {
				want = "already exists"
			}
			if err == nil || !strings.Contains(string(output), want) {
				t.Fatalf("expected %q failure, got %s, %v", want, output, err)
			}
			if target, err := os.Readlink(filepath.Join(root, "current")); err != nil || target != "versions/old" {
				t.Fatalf("previous environment changed: %q, %v", target, err)
			}
			if entries, err := os.ReadDir(filepath.Join(root, "versions")); err != nil || len(entries) != 1 || entries[0].Name() != "old" {
				t.Fatalf("failed payload not cleaned up: %v, %v", entries, err)
			}
			if conflict {
				if contents, err := os.ReadFile(link); err != nil || string(contents) != "existing CLI" {
					t.Fatalf("unmanaged command changed: %q, %v", contents, err)
				}
			}
		})
	}
}

func TestHFRestoredWithoutRestoreFlag(t *testing.T) {
	c := inspectHF(nil)
	c.present, c.ready = false, false
	diff := planComponents([]component{c}, installedComponents{"hf": true}, false).Components[0]
	if diff.Policy != "required" || diff.Action != "install" {
		t.Fatalf("removed hf must be restored: %+v", diff)
	}
}
