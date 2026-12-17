package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// install.sh, run against a local server holding a stand-in release. The
// stand-in head is a shell script, so `hook ensure` touches nothing; the test
// HOME is a temp dir anyway. The script runs in its own session, with no
// controlling terminal, so it never offers to edit a shell rc file.

const (
	oldLauncherHeader = "#!/usr/bin/env bash\n# Launch tmux sessions with a Claude Code environment.\n# Usage: claudemux [-n] [dir|query ...]\n"
	// A Go binary carries its module path; these files stand in for heads
	// built as claudemux, as ondeck before /v2, and as ondeck/v2.
	oldHeadBody  = "\x7fELF....path\tgithub.com/mquinnv/claudemux/cmd/claudemux-head\x00...."
	ondeckHeadV1 = "\xcf\xfa\xed\xfe....path\tgithub.com/mquinnv/ondeck/cmd/ondeck-head\x00...."
	ondeckHeadV2 = "\xcf\xfa\xed\xfe....path\tgithub.com/mquinnv/ondeck/v2/cmd/ondeck-head\x00...."
)

// releaseServer serves a release of version 9.9.9 whose tarball is named
// <name>_9.9.9_<os>_<arch>.tar.gz: ondeck, or claudemux for a release from
// before the rename.
func releaseServer(t *testing.T, name string) *httptest.Server {
	t.Helper()
	files := map[string]string{
		"ondeck-head":              "#!/bin/sh\necho \"new head $*\"\n",
		"ondeck":                   "#!/bin/sh\necho new launcher\n",
		"ondeck-tab-color":         "#!/bin/sh\n",
		"project-color-resolve.sh": "#!/bin/sh\n",
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "./" + name, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	tarball := fmt.Sprintf("%s_9.9.9_%s_%s.tar.gz", name, runtime.GOOS, runtime.GOARCH)
	sums := fmt.Sprintf("%x  %s\n", sha256.Sum256(buf.Bytes()), tarball)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + tarball:
			w.Write(buf.Bytes())
		case "/SHA256SUMS":
			w.Write([]byte(sums))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runInstall(t *testing.T, srv *httptest.Server, home string, env ...string) string {
	t.Helper()
	out, err := installCmd(srv, home, env...).CombinedOutput()
	if err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	return string(out)
}

func installCmd(srv *httptest.Server, home string, env ...string) *exec.Cmd {
	cmd := exec.Command("sh", filepath.Join("..", "..", "install.sh"))
	cmd.Env = append([]string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"SHELL=/bin/sh",
		"ONDECK_DOWNLOAD_URL=" + srv.URL,
	}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

// listing describes each entry of dir: "name -> target" for a link, "name"
// for a file.
func listing(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if target, err := os.Readlink(p); err == nil {
			out = append(out, e.Name()+" -> "+target)
		} else {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestInstallScript(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("install.sh supports amd64 and arm64 only")
	}
	srv := releaseServer(t, "ondeck")
	linked := "claudemux -> ondeck|claudemux-head -> ondeck-head|ondeck|ondeck-head|ondeck-tab-color|project-color-resolve.sh"

	for _, tc := range []struct {
		name     string
		existing map[string]string // files already in the prefix
		oldEnv   bool              // use CLAUDEMUX_PREFIX/CLAUDEMUX_VERSION
		want     string
		wantMsg  string
	}{
		{name: "fresh", want: linked},
		{name: "old env names, version without v", oldEnv: true, want: linked},
		{
			name:     "over a claudemux install",
			existing: map[string]string{"claudemux": oldLauncherHeader + "echo old\n", "claudemux-head": oldHeadBody, "project-color-resolve.sh": "#!/bin/sh\n"},
			want:     linked,
		},
		{
			name:     "over a head built as ondeck",
			existing: map[string]string{"claudemux-head": ondeckHeadV1},
			want:     linked,
		},
		{
			name:     "over a head built as ondeck/v2",
			existing: map[string]string{"claudemux-head": ondeckHeadV2},
			want:     linked,
		},
		{
			name:     "over unrelated files",
			existing: map[string]string{"claudemux": "#!/bin/sh\necho mine\n", "claudemux-head": "#!/bin/sh\necho mine\n"},
			want:     "claudemux|claudemux-head|ondeck|ondeck-head|ondeck-tab-color|project-color-resolve.sh",
			wantMsg:  "left PREFIX/claudemux alone: it is not a claudemux or ondeck file",
		},
		{
			// Naming the module path is not enough: the head must be a binary.
			name:     "over a wrapper script",
			existing: map[string]string{"claudemux-head": "#!/bin/sh\n# go install github.com/mquinnv/claudemux/cmd/claudemux-head\nexec ~/src/claudemux-head \"$@\"\n"},
			want:     "claudemux -> ondeck|claudemux-head|ondeck|ondeck-head|ondeck-tab-color|project-color-resolve.sh",
			wantMsg:  "left PREFIX/claudemux-head alone",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			prefix := filepath.Join(home, "prefix")
			os.MkdirAll(prefix, 0o755)
			for name, body := range tc.existing {
				if err := os.WriteFile(filepath.Join(prefix, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			env := []string{"ONDECK_PREFIX=" + prefix, "ONDECK_VERSION=v9.9.9"}
			if tc.oldEnv {
				env = []string{"CLAUDEMUX_PREFIX=" + prefix, "CLAUDEMUX_VERSION=9.9.9"}
			}
			out := runInstall(t, srv, home, env...)
			if got := strings.Join(listing(t, prefix), "|"); got != tc.want {
				t.Errorf("prefix holds\n  %s\nwant\n  %s\ninstall output:\n%s", got, tc.want, out)
			}
			if !strings.Contains(out, "new head hook ensure") {
				t.Errorf("hook ensure was not run through ondeck-head:\n%s", out)
			}
			if tc.wantMsg != "" && !strings.Contains(out, strings.ReplaceAll(tc.wantMsg, "PREFIX", prefix)) {
				t.Errorf("output lacks %q:\n%s", tc.wantMsg, out)
			}
			if tc.wantMsg != "" {
				for name, body := range tc.existing {
					if got, _ := os.ReadFile(filepath.Join(prefix, name)); string(got) != body {
						t.Errorf("%s was changed", name)
					}
				}
			}

			// A second run changes nothing.
			out = runInstall(t, srv, home, env...)
			if got := strings.Join(listing(t, prefix), "|"); got != tc.want {
				t.Errorf("after a rerun the prefix holds\n  %s\nwant\n  %s\n%s", got, tc.want, out)
			}
		})
	}
}

// A link of ours that pointed into a source checkout is moved, and says so.
func TestInstallScriptRepointsOurLink(t *testing.T) {
	srv := releaseServer(t, "ondeck")
	home := t.TempDir()
	prefix := filepath.Join(home, "prefix")
	checkout := filepath.Join(home, "src", "claudemux", "bin", "claudemux")
	os.MkdirAll(prefix, 0o755)
	os.MkdirAll(filepath.Dir(checkout), 0o755)
	if err := os.WriteFile(checkout, []byte(oldLauncherHeader), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(checkout, filepath.Join(prefix, "claudemux")); err != nil {
		t.Fatal(err)
	}
	out := runInstall(t, srv, home, "ONDECK_PREFIX="+prefix, "ONDECK_VERSION=v9.9.9")
	want := "ondeck: " + filepath.Join(prefix, "claudemux") + " pointed to " + checkout + "; it now points to ondeck."
	if !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if target, _ := os.Readlink(filepath.Join(prefix, "claudemux")); target != "ondeck" {
		t.Errorf("claudemux -> %q, want ondeck", target)
	}
	if got, _ := os.ReadFile(checkout); string(got) != oldLauncherHeader {
		t.Error("the checkout's launcher was changed")
	}
}

// A release from before the rename stops before changing anything and names
// the command that installs it with its own installer.
func TestInstallScriptPreRenameRelease(t *testing.T) {
	srv := releaseServer(t, "claudemux")
	for _, version := range []string{"9.9.9", "v9.9.9"} {
		home := t.TempDir()
		prefix := filepath.Join(home, "prefix")
		os.MkdirAll(prefix, 0o755)
		os.Symlink("ondeck", filepath.Join(prefix, "claudemux"))
		os.WriteFile(filepath.Join(prefix, "ondeck"), []byte(oldLauncherHeader), 0o755)
		before := strings.Join(listing(t, prefix), "|")

		out, err := installCmd(srv, home, "CLAUDEMUX_PREFIX="+prefix, "ONDECK_VERSION="+version).CombinedOutput()
		if err == nil {
			t.Fatalf("version %s: install.sh succeeded, want it to stop:\n%s", version, out)
		}
		want := `curl -fsSL https://raw.githubusercontent.com/mquinnv/ondeck/v9.9.9/install.sh | CLAUDEMUX_PREFIX="` + prefix + `" CLAUDEMUX_VERSION=v9.9.9 sh`
		if !strings.Contains(string(out), want) {
			t.Errorf("version %s: output lacks\n  %s\n%s", version, want, out)
		}
		if after := strings.Join(listing(t, prefix), "|"); after != before {
			t.Errorf("version %s: prefix changed from %s to %s", version, before, after)
		}
		if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil {
			t.Errorf("version %s: hook ensure ran", version)
		}
	}
}

// Every shipped file is named in all three places that list them: the
// release workflow, install.sh and the formula. A file the tarball lacks
// fails the formula; a file install.sh skips is silently missing.
func TestShippedFilesListedEverywhere(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	lines := map[string]string{
		".github/workflows/release.yml": `cp bin/ondeck bin/ondeck-tab-color bin/project-color-resolve.sh "$stage/"`,
		"install.sh":                    "for f in ondeck-head ondeck ondeck-tab-color project-color-resolve.sh; do",
		"packaging/homebrew/ondeck.rb":  `libexec.install "ondeck-head", "ondeck", "ondeck-tab-color", "project-color-resolve.sh"`,
	}
	for file, want := range lines {
		if !strings.Contains(read(file), want) {
			t.Errorf("%s lacks\n  %s", file, want)
		}
	}
}
