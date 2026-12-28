//go:build linux

package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// TestSyncReachesTheDisk makes the kernel fail the server's real fsync calls.
// Only a server that makes them, and waits for them, can notice.
func TestSyncReachesTheDisk(t *testing.T) {
	strace, err := exec.LookPath("strace")
	if err != nil {
		if os.Getenv("MOZ_TEST_REQUIRE_STRACE") != "" {
			t.Fatal(err)
		}
		t.Skip("strace is not installed")
	}

	tests := []struct {
		name string
		sync string
		path string // Relative to the data directory
		want int
	}{
		{"data file with sync", "always", "store.log", http.StatusInternalServerError},
		{"directory of a new file with sync", "always", ".", http.StatusInternalServerError},
		{"data file without sync", "none", "store.log", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(dir, "store.log")
			server := serverCommand(t, dir, []string{"MOZ_API_KEY=test-key"},
				"-addr", "127.0.0.1:0", "-data", data, "-sync", tt.sync)

			cmd := exec.Command(strace, append([]string{"-f", "-qq", "-o", filepath.Join(t.TempDir(), "trace"),
				"-P", filepath.Join(dir, tt.path), "-e", "trace=fsync,fdatasync", "-e", "inject=fsync,fdatasync:error=EIO",
			}, server.Args...)...)
			cmd.Dir, cmd.Env = server.Dir, server.Env
			// Killing only strace would leave the server running
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			url, _ := startCommand(t, cmd)
			t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })

			if status, body := request(t, "PUT", url+"/api/v1/kv/key-1", `{"value":"apple"}`); status != tt.want {
				t.Errorf("PUT = %d %s, want %d", status, body, tt.want)
			}
		})
	}
}
