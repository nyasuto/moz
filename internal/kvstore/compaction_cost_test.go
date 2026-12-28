package kvstore

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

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

func TestAutoCompaction(t *testing.T) {
	const never = 1 << 30
	bySize := CompactionConfig{Enabled: true, MaxFileSize: 1000, MaxOperations: never, CompactionRatio: 0.5}
	byCount := CompactionConfig{Enabled: true, MaxFileSize: never, MaxOperations: 50, CompactionRatio: 0.5}
	byRatio := CompactionConfig{Enabled: true, MaxFileSize: never, MaxOperations: never, CompactionRatio: 0.5}

	newKeys := func(t *testing.T, store *KVStore) {
		for i := range 100 {
			mustPut(t, store, fmt.Sprintf("key-%d", i), strings.Repeat("v", 50))
		}
	}
	sameKey := func(t *testing.T, store *KVStore) {
		for range 100 {
			mustPut(t, store, "same", strings.Repeat("v", 50))
		}
	}
	deleteKeys := func(count int) func(t *testing.T, store *KVStore) {
		return func(t *testing.T, store *KVStore) {
			newKeys(t, store)
			for i := range count {
				if err := store.Delete(fmt.Sprintf("key-%d", i)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	tests := []struct {
		name   string
		config CompactionConfig
		write  func(t *testing.T, store *KVStore)
		want   bool
	}{
		{"size, only live entries", bySize, newKeys, false},
		{"size, mostly overwritten entries", bySize, sameKey, true},
		{"count, only live entries", byCount, newKeys, false},
		{"count, mostly overwritten entries", byCount, sameKey, true},
		{"ratio, less than half are deletions", byRatio, deleteKeys(99), false},
		{"ratio, half are deletions", byRatio, deleteKeys(100), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := openCompactingStore(t, tt.config)
			tt.write(t, store)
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

func TestAutoCompaction_FailureIsNotRetriedOnEveryWrite(t *testing.T) {
	store := openCompactingStore(t, CompactionConfig{Enabled: true, MaxFileSize: DefaultMaxFileSize, MaxOperations: 1, CompactionRatio: 0})
	attempts, broken := 0, true
	hookSync(t, func(*os.File) error { // Without SyncWrites, only compaction syncs
		attempts++
		if broken {
			return errors.New("disk error")
		}
		return nil
	}, syncDir)
	write := func(count int) {
		for range count {
			mustPut(t, store, "a", "1")
			store.background.Wait()
		}
	}

	write(100)
	if attempts != 1 {
		t.Errorf("%d attempts in 100 writes, want 1", attempts)
	}
	broken = false
	write(DefaultMaxOperations)
	if store.lastCompaction == 0 {
		t.Error("compaction was never tried again")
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
	store := openCompactingStore(t, DefaultCompactionConfig())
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
