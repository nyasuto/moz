package kvstore

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// neverByCount leaves only the triggers by file size and deletion ratio.
func neverByCount(maxFileSize int64) CompactionConfig {
	return CompactionConfig{Enabled: true, MaxFileSize: maxFileSize, MaxOperations: 1 << 30, CompactionRatio: DefaultCompactionRatio}
}

func openCompactingStore(t *testing.T, config CompactionConfig) *KVStore {
	t.Helper()
	store, err := Open(t.TempDir()+"/moz.log", config, StorageConfig{Format: "text"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func mustPut(t *testing.T, store *KVStore, key, value string) {
	t.Helper()
	if err := store.Put(key, value); err != nil {
		t.Fatalf("Put(%q) failed: %v", key, err)
	}
}

func TestAutoCompaction_BySize(t *testing.T) {
	tests := []struct {
		name string
		key  func(i int) string
		want bool
	}{
		{"live entries alone exceed the limit", func(i int) string { return fmt.Sprintf("key-%d", i) }, false},
		{"file is mostly overwritten entries", func(int) string { return "same" }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := openCompactingStore(t, neverByCount(1000))
			for i := range 100 {
				mustPut(t, store, tt.key(i), strings.Repeat("v", 50))
			}
			store.background.Wait()

			stats, err := store.GetCompactionStats()
			if err != nil {
				t.Fatal(err)
			}
			if got := stats.LastCompaction != 0; got != tt.want {
				t.Errorf("compacted = %v, want %v (file size %d)", got, tt.want, stats.FileSize)
			}
		})
	}
}

// The counts that decide about compaction are kept up to date by each write.
// They must stay equal to what reading the file gives.
func TestLogState_MatchesFile(t *testing.T) {
	store := openCompactingStore(t, CompactionConfig{})
	check := func(step string) {
		t.Helper()
		if err := store.loadMemoryMap(); err != nil {
			t.Fatal(err)
		}
		want, err := NewLogReader(store.logFile).readState()
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(store.state, want) {
			t.Errorf("%s: state = %+v, file has %+v", step, *store.state, *want)
		}
	}

	mustPut(t, store, "a", "1")
	mustPut(t, store, "b", "22")
	check("new keys")
	mustPut(t, store, "a", "longer")
	check("overwrite")
	if err := store.Delete("b"); err != nil {
		t.Fatal(err)
	}
	check("delete")
	if err := store.Compact(); err != nil {
		t.Fatal(err)
	}
	mustPut(t, store, "c", "3") // The first write after a compaction
	check("write after compaction")
	if err := store.Compact(); err != nil {
		t.Fatal(err)
	}
	check("compaction")

	stats, err := store.GetCompactionStats()
	if err != nil {
		t.Fatal(err)
	}
	if store.state.liveBytes != stats.FileSize {
		t.Errorf("liveBytes = %d, but the compacted file has %d bytes", store.state.liveBytes, stats.FileSize)
	}
}

// Reading or writing one entry must not go through all the others.
func TestSingleEntryCost_IndependentOfStoreSize(t *testing.T) {
	store := openCompactingStore(t, neverByCount(DefaultMaxFileSize))
	const entries = 5000
	for i := range entries {
		mustPut(t, store, fmt.Sprintf("key-%d", i), "value")
	}

	operations := map[string]func() error{
		"Get": func() error { _, err := store.Get("key-1"); return err },
		"Put": func() error { return store.Put("key-1", "value") },
		"PutIfAbsent": func() error {
			_, _, err := store.PutIfAbsent("key-1", "value")
			return err
		},
		"Delete of a missing key": func() error {
			if err := store.Delete("missing"); err == nil {
				return fmt.Errorf("deleted a missing key")
			}
			return nil
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			const rounds = 20
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for range rounds {
				if err := operation(); err != nil {
					t.Fatal(err)
				}
			}
			runtime.ReadMemStats(&after)
			// Copying the map or reading the file takes over 100 KB
			if got := (after.TotalAlloc - before.TotalAlloc) / rounds; got > 10_000 {
				t.Errorf("allocates %d bytes with %d entries in the store", got, entries)
			}
		})
	}
}
