package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestInstalledVersion(t *testing.T) {
	for _, tc := range []struct{ build, module, want string }{
		{"dev", "v0.3.1", "0.3.1"},
		{"0.3.2", "v0.3.1", "0.3.2"},
		{"dev", "(devel)", "dev"},
		{"dev", "v0.3.2-rc.1", "dev"},
		{"dev", "", "dev"},
	} {
		if got := installedVersion(tc.build, tc.module); got != tc.want {
			t.Errorf("installedVersion(%q, %q) = %q, want %q", tc.build, tc.module, got, tc.want)
		}
	}
}

func TestUpdateReleasePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, current, latest string
		force                 bool
		wantExit              int
		install               bool
	}{
		{"older patch", "0.3.1", "0.3.0", false, exitGeneric, false},
		{"local tag", "v0.3.1", "0.3.0", false, exitGeneric, false},
		{"forced downgrade", "0.3.1", "0.3.0", true, exitGeneric, false},
		{"older legacy patch", "0.3.0", "0.2.9", true, exitGeneric, false},
		{"older minor", "0.10.0", "0.9.9", false, exitGeneric, false},
		{"older major", "1.0.0", "0.99.99", false, exitGeneric, false},
		{"equal", "0.3.1", "0.3.1\n", false, exitOK, false},
		{"reinstall", "0.3.1", "0.3.1\r\n", true, exitOK, true},
		{"new patch", "0.3.9", "0.3.10", false, exitOK, true},
		{"new minor", "0.9.9", "0.10.0", false, exitOK, true},
		{"new major", "0.99.99", "1.0.0", false, exitOK, true},
		{"dev", "dev", "0.3.1", false, exitOK, true},
		{"unknown local", "custom", "0.3.1", true, exitGeneric, false},
		{"empty", "dev", "", false, exitGeneric, false},
		{"dev response", "dev", "dev", true, exitGeneric, false},
		{"html", "0.3.0", "<html>error</html>", false, exitGeneric, false},
		{"extra line", "0.3.0", "0.3.1\n0.3.2", false, exitGeneric, false},
		{"missing component", "0.3.0", "0.4", false, exitGeneric, false},
		{"negative", "0.3.0", "1.-1.0", false, exitGeneric, false},
		{"leading zero", "0.3.0", "0.03.1", false, exitGeneric, false},
		{"suffix", "0.3.0", "0.3.1-rc.1", false, exitGeneric, false},
		{"overflow", "0.3.0", "18446744073709551616.0.0", false, exitGeneric, false},
		{"oversized", "dev", "0.3.1" + strings.Repeat(" ", 4096), false, exitGeneric, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := version
			version = tc.current
			t.Cleanup(func() { version = old })
			var downloads atomic.Int32
			name := binaryName(runtime.GOOS, runtime.GOARCH)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/VERSION":
					fmt.Fprint(w, tc.latest)
				case "/SHA256SUMS":
					downloads.Add(1)
					fmt.Fprintf(w, "%x  %s\n%x  VERSION\n", sha256.Sum256([]byte("new")), name, sha256.Sum256([]byte(tc.latest)))
				case "/" + name:
					downloads.Add(1)
					fmt.Fprint(w, "new")
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			h, exe := updateHarness(t, srv)
			args := []string{"update"}
			if tc.force {
				args = append(args, "--force")
			}
			if code := h.run(args...); code != tc.wantExit {
				t.Errorf("exit %d, want %d: %s", code, tc.wantExit, h.errb)
			}
			want := "old"
			if tc.install {
				want = "new"
			} else if downloads.Load() != 0 {
				t.Error("downloaded release files without an eligible version")
			}
			if got, err := os.ReadFile(exe); err != nil || string(got) != want {
				t.Errorf("binary = %q, want %q, err = %v", got, want, err)
			}
		})
	}
}

func updateHarness(t *testing.T, srv *httptest.Server) (*harness, string) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "gpunz")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, nil, "")
	h.a.updateBase = srv.URL + "/"
	h.a.exePath = func() (string, error) { return exe, nil }
	return h, exe
}

func TestUpdateRejectsInconsistentRelease(t *testing.T) {
	for _, scenario := range []string{"duplicate checksum", "malformed checksum", "empty file", "release changed",
		"stale legacy pair", "stale bound pair", "duplicate version checksum", "different line endings"} {
		t.Run(scenario, func(t *testing.T) {
			old := version
			version = "0.3.1"
			t.Cleanup(func() { version = old })
			name := binaryName(runtime.GOOS, runtime.GOARCH)
			binary := "new"
			if scenario == "empty file" {
				binary = ""
			} else if strings.HasPrefix(scenario, "stale") {
				binary = "cached 0.3.0 binary"
			}
			sums := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(binary)), name)
			versionLine := fmt.Sprintf("%x  VERSION\n", sha256.Sum256([]byte("0.3.2\n")))
			switch scenario {
			case "duplicate checksum":
				sums += sums
			case "malformed checksum":
				sums = strings.Repeat("z", 64) + "  " + name + "\n"
			case "stale legacy pair":
				versionLine = ""
			case "stale bound pair":
				versionLine = fmt.Sprintf("%x  VERSION\n", sha256.Sum256([]byte("0.3.0\n")))
			case "duplicate version checksum":
				versionLine += versionLine
			case "different line endings":
				versionLine = fmt.Sprintf("%x  VERSION\n", sha256.Sum256([]byte("0.3.2\r\n")))
			}
			sums += versionLine
			var checks atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/VERSION":
					if checks.Add(1) > 1 && scenario == "release changed" {
						fmt.Fprint(w, "0.3.0")
						return
					}
					fmt.Fprint(w, "0.3.2\n")
				case "/SHA256SUMS":
					fmt.Fprint(w, sums)
				case "/" + name:
					if scenario != "empty file" && scenario != "release changed" {
						t.Error("downloaded a binary with invalid checksum metadata")
					}
					fmt.Fprint(w, binary)
				}
			}))
			defer srv.Close()
			h, exe := updateHarness(t, srv)
			if code := h.run("update"); code == exitOK {
				t.Error("update should have failed")
			}
			if got, err := os.ReadFile(exe); err != nil || string(got) != "old" {
				t.Errorf("binary changed: %q, err = %v", got, err)
			}
			if entries, err := os.ReadDir(filepath.Dir(exe)); err != nil || len(entries) != 1 {
				t.Errorf("temporary files left behind: %v, err = %v", entries, err)
			}
		})
	}
}
