package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for moz-server, so that the tests can
// start and kill a real process.
func TestMain(m *testing.M) {
	if os.Getenv("MOZ_SERVER_TEST_PROCESS") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func serverCommand(t *testing.T, dir string, env []string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Dir = dir
	cmd.Env = append(env, "MOZ_SERVER_TEST_PROCESS=1")
	return cmd
}

// startServer starts the server and returns its base URL and a function that
// kills it without warning.
func startServer(t *testing.T, dir string, env []string, args ...string) (string, func()) {
	t.Helper()
	return startCommand(t, serverCommand(t, dir, env, args...))
}

func startCommand(t *testing.T, cmd *exec.Cmd) (string, func()) {
	t.Helper()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	t.Cleanup(kill)

	lines := make(chan string, 1)
	go func() {
		reader := bufio.NewReader(stdout)
		line, _ := reader.ReadString('\n')
		lines <- line
		_, _ = io.Copy(io.Discard, reader)
	}()
	select {
	case line := <-lines:
		addr, ok := strings.CutPrefix(strings.TrimSpace(line), "moz-server listening on ")
		if !ok {
			t.Fatalf("unexpected first line: %q", line)
		}
		return "http://" + addr, kill
	case <-time.After(10 * time.Second):
		t.Fatal("server did not start")
		return "", nil
	}
}

func request(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "ApiKey test-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

func TestDataSurvivesKillAndRestart(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	env := []string{"MOZ_API_KEY=test-key"}
	args := []string{"-addr", "127.0.0.1:0", "-data", "data/store.bin"}

	url, kill := startServer(t, dir, env, args...)
	if status, body := request(t, "PUT", url+"/api/v1/kv/key-1", `{"value":"apple"}`); status != http.StatusOK {
		t.Fatalf("PUT = %d %s", status, body)
	}
	kill()

	if _, err := os.Stat(filepath.Join(dir, "moz.log")); !os.IsNotExist(err) {
		t.Errorf("moz.log was created in the working directory: %v", err)
	}
	url, _ = startServer(t, dir, env, args...)
	status, body := request(t, "GET", url+"/api/v1/kv/key-1", "")
	if status != http.StatusOK || !strings.Contains(body, `"value":"apple"`) {
		t.Errorf("GET after restart = %d %s", status, body)
	}
}

func TestSecondServerCannotUseTheSameData(t *testing.T) {
	dir := t.TempDir()
	env := []string{"MOZ_API_KEY=test-key"}
	url, _ := startServer(t, dir, env, "-addr", "127.0.0.1:0", "-data", "store.log")
	if status, body := request(t, "PUT", url+"/api/v1/kv/key-1", `{"value":"apple"}`); status != http.StatusOK {
		t.Fatalf("PUT = %d %s", status, body)
	}

	output, err := serverCommand(t, dir, env, "-addr", "127.0.0.1:0", "-data", "store.log").CombinedOutput()
	if err == nil || !strings.Contains(string(output), "in use by another process") {
		t.Errorf("second server: error = %v, output = %q", err, output)
	}
	if status, body := request(t, "GET", url+"/api/v1/kv/key-1", ""); status != http.StatusOK {
		t.Errorf("GET from the first server = %d %s", status, body)
	}
}

func TestListensOnLoopbackUnlessTold(t *testing.T) {
	env := []string{"MOZ_API_KEY=test-key"}
	tests := []struct {
		name string
		args []string
		want func(net.IP) bool
	}{
		{"port only", []string{"-port", "0"}, net.IP.IsLoopback},
		// Shown as 0.0.0.0 or [::], depending on whether the machine has IPv6
		{"all interfaces", []string{"-addr", ":0"}, net.IP.IsUnspecified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url, _ := startServer(t, t.TempDir(), env, tt.args...)
			host, _, err := net.SplitHostPort(strings.TrimPrefix(url, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			if !tt.want(net.ParseIP(host)) {
				t.Errorf("listening on %s", host)
			}
		})
	}
}

func TestServerRefusesToStart(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		args []string
		want string
	}{
		{"no credentials", nil, nil, "no credentials configured"},
		{"password without username", []string{"MOZ_PASSWORD=pw"}, nil, "must be set together"},
		{"missing data directory", []string{"MOZ_API_KEY=k"}, []string{"-data", "missing/store.log"}, "failed to find data directory"},
		{"bad address", []string{"MOZ_API_KEY=k"}, []string{"-addr", "8080"}, "missing port in address"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := serverCommand(t, t.TempDir(), tt.env, tt.args...).CombinedOutput()
			if err == nil || !strings.Contains(string(output), tt.want) {
				t.Errorf("error = %v, output = %q, want one containing %q", err, output, tt.want)
			}
		})
	}
}
