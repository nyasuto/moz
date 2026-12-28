package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nyasuto/moz/internal/kvstore"
)

// TestMain lets the test binary stand in for moz, so that the tests can run real
// commands.
func TestMain(m *testing.M) {
	if os.Getenv("MOZ_TEST_PROCESS") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// workDir returns a directory for data and for the daemon's socket, whose path
// has to be short.
func workDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "moz")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func mozCommand(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Dir = dir
	cmd.Env = []string{"MOZ_TEST_PROCESS=1", "TMPDIR=" + dir}
	return cmd
}

// moz runs a command and returns its output and whether it reported success.
func moz(t *testing.T, dir string, args ...string) (string, bool) {
	t.Helper()
	output, err := mozCommand(t, dir, args...).CombinedOutput()
	return string(output), err == nil
}

func mustMoz(t *testing.T, dir string, args ...string) string {
	t.Helper()
	output, ok := moz(t, dir, args...)
	if !ok {
		t.Fatalf("moz %s failed: %s", strings.Join(args, " "), output)
	}
	return output
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestWritesFailWhileFileIsInUse(t *testing.T) {
	dir := workDir(t)
	path := filepath.Join(dir, "moz.log")
	server, err := kvstore.Open(path, kvstore.DefaultCompactionConfig(), kvstore.StorageConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Put("a", "1"); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, path)

	writes := map[string][]string{
		"put":            {"put", "b", "2"},
		"del":            {"del", "a"},
		"compact":        {"compact"},
		"batch":          {"batch", "get", "a", "put", "b", "2"},
		"daemon":         {"daemon", "start"},
		"pool":           {"pool", "test", "1", "1"},
		"symbolic links": {"put", "b", "2"},
	}
	for name, args := range writes {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // Each one waits for the lock
			dir := dir
			if name == "symbolic links" {
				link := workDir(t)
				if err := os.Symlink(path, filepath.Join(link, "moz.log")); err != nil {
					t.Fatal(err)
				}
				dir = link
			}
			if output, ok := moz(t, dir, args...); ok || !strings.Contains(output, "in use by another process") {
				t.Errorf("success = %v, output = %q", ok, output)
			}
		})
	}
	t.Cleanup(func() { // After the parallel tests
		if after := readFile(t, path); after != before {
			t.Errorf("file = %q, want it unchanged: %q", after, before)
		}
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})

	t.Run("reading still works", func(t *testing.T) {
		if got := mustMoz(t, dir, "get", "a"); got != "1\n" {
			t.Errorf("get a = %q", got)
		}
		if got := mustMoz(t, dir, "batch", "get", "a"); !strings.Contains(got, "Successful: 1") {
			t.Errorf("batch get a = %q", got)
		}
	})
}

func TestPutAfterTornEntry(t *testing.T) {
	dir := workDir(t)
	path := filepath.Join(dir, "moz.log")
	if err := os.WriteFile(path, []byte("a\t1\nb\t{torn"), 0600); err != nil {
		t.Fatal(err)
	}

	mustMoz(t, dir, "put", "c", "3")
	for key, want := range map[string]string{"a": "1\n", "c": "3\n"} {
		if got := mustMoz(t, dir, "get", key); got != want {
			t.Errorf("get %s = %q, want %q", key, got, want)
		}
	}
	if got := readFile(t, path+".incomplete"); got != "b\t{torn\n" {
		t.Errorf("entry set aside = %q", got)
	}
}

func TestParallelPutsWaitForEachOther(t *testing.T) {
	dir := workDir(t)
	const count = 20
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			if output, ok := moz(t, dir, "put", "key-"+strconv.Itoa(i), "v"); !ok {
				t.Errorf("put %d failed: %s", i, output)
			}
		})
	}
	wg.Wait()
	if got := strings.Count(mustMoz(t, dir, "list"), "key-"); got != count {
		t.Errorf("%d keys stored, want %d", got, count)
	}
}

// A command must not exit while the compaction that it started is running.
func TestCompactionFinishesBeforeExit(t *testing.T) {
	dir := workDir(t)
	mustMoz(t, dir, "put", "a", "1")
	mustMoz(t, dir, "del", "a") // Half of the entries are deletions now
	if got := readFile(t, filepath.Join(dir, "moz.log")); got != "" {
		t.Errorf("file = %q, want it compacted", got)
	}
}

func TestBinaryFormatDoesNotDamageConvertedFile(t *testing.T) {
	dir := workDir(t)
	mustMoz(t, dir, "--format=binary", "put", "a", "1") // Text, for now
	if got := mustMoz(t, dir, "--format=binary", "get", "a"); got != "1\n" {
		t.Errorf("get a = %q", got)
	}

	dir = workDir(t)
	mustMoz(t, dir, "put", "a", "1")
	mustMoz(t, dir, "convert", "text", "binary")
	before := readFile(t, filepath.Join(dir, "moz.bin"))
	if output, ok := moz(t, dir, "--format=binary", "put", "b", "2"); ok {
		t.Errorf("put into a converted file succeeded: %s", output)
	}
	if after := readFile(t, filepath.Join(dir, "moz.bin")); after != before {
		t.Errorf("converted file changed from %q to %q", before, after)
	}
}

func TestDaemonOwnsTheFile(t *testing.T) {
	dir := workDir(t)
	daemon := mozCommand(t, dir, "daemon", "start")
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = daemon.Process.Kill()
		_ = daemon.Wait()
	})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if output, _ := moz(t, dir, "daemon", "status"); strings.Contains(output, "is running") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not start")
		}
	}

	mustMoz(t, dir, "put", "a", "1") // Through the daemon
	if got := mustMoz(t, dir, "get", "a"); got != "1\n" {
		t.Errorf("get a = %q", got)
	}
	if output, ok := moz(t, dir, "--local", "put", "b", "2"); ok || !strings.Contains(output, "in use by another process") {
		t.Errorf("local put: success = %v, output = %q", ok, output)
	}
	if output, ok := moz(t, dir, "del", "missing"); ok || !strings.Contains(output, "key not found") {
		t.Errorf("del of a missing key: success = %v, output = %q", ok, output)
	}
}
