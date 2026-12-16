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
	// A Go binary carries its module path; this file stands in for one.
	oldHeadBody = "\x7fELF....path\tgithub.com/mquinnv/claudemux/cmd/claudemux-head\x00...."
)

func releaseServer(t *testing.T) *httptest.Server {
	t.Helper()
	files := map[string]string{
		"ondeck-head":              "#!/bin/sh\necho \"new head $*\"\n",
		"ondeck":                   "#!/bin/sh\necho new launcher\n",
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
	tarball := fmt.Sprintf("ondeck_9.9.9_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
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
	cmd := exec.Command("sh", filepath.Join("..", "..", "install.sh"))
	cmd.Env = append([]string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"SHELL=/bin/sh",
		"ONDECK_DOWNLOAD_URL=" + srv.URL,
	}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	return string(out)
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
	srv := releaseServer(t)
	linked := "claudemux -> ondeck|claudemux-head -> ondeck-head|ondeck|ondeck-head|project-color-resolve.sh"

	for _, tc := range []struct {
		name     string
		existing map[string]string // files already in the prefix
		oldEnv   bool              // use CLAUDEMUX_PREFIX/CLAUDEMUX_VERSION
		want     string
		wantMsg  string
	}{
		{name: "fresh", want: linked},
		{name: "old env names", oldEnv: true, want: linked},
		{
			name:     "over a claudemux install",
			existing: map[string]string{"claudemux": oldLauncherHeader + "echo old\n", "claudemux-head": oldHeadBody, "project-color-resolve.sh": "#!/bin/sh\n"},
			want:     linked,
		},
		{
			name:     "over unrelated files",
			existing: map[string]string{"claudemux": "#!/bin/sh\necho mine\n", "claudemux-head": "#!/bin/sh\necho mine\n"},
			want:     "claudemux|claudemux-head|ondeck|ondeck-head|project-color-resolve.sh",
			wantMsg:  "left PREFIX/claudemux alone: it is not a claudemux or ondeck file",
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
				env = []string{"CLAUDEMUX_PREFIX=" + prefix, "CLAUDEMUX_VERSION=v9.9.9"}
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
