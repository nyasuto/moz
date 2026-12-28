package kvstore

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func TestPutIfAbsent(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "store.log"), true)

	steps := []struct {
		name     string
		before   func() error
		value    string
		existing string
		created  bool
	}{
		{"new key", nil, "first", "", true},
		{"existing key", nil, "second", "first", false},
		{"overwritten key", func() error { return store.Put("key", "third") }, "fourth", "third", false},
		{"deleted key", func() error { return store.Delete("key") }, "fifth", "", true},
		{"after compaction", store.Compact, "sixth", "fifth", false},
	}
	for _, step := range steps {
		if step.before != nil {
			if err := step.before(); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
		}
		existing, created, err := store.PutIfAbsent("key", step.value)
		if err != nil || existing != step.existing || created != step.created {
			t.Errorf("%s: got %q, %v, %v; want %q, %v", step.name, existing, created, err, step.existing, step.created)
		}
	}

	if _, created, err := store.PutIfAbsent("bad\tkey", "x"); err == nil || created {
		t.Errorf("invalid key: created = %v, error = %v", created, err)
	}
}

func TestPutIfAbsentHasOneWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.log")
	// CompactionRatio 0 compacts all the time
	store, err := Open(path, CompactionConfig{Enabled: true, MaxFileSize: DefaultMaxFileSize, MaxOperations: DefaultMaxOperations, CompactionRatio: 0},
		StorageConfig{SyncWrites: false})
	if err != nil {
		t.Fatal(err)
	}

	const keys, senders = 20, 8
	winners := make([][]string, keys)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for key := range keys {
		for sender := range senders {
			wg.Add(1)
			go func() {
				defer wg.Done()
				value := fmt.Sprintf("sender-%d", sender)
				_, created, err := store.PutIfAbsent(fmt.Sprintf("key-%d", key), value)
				if err != nil {
					t.Errorf("PutIfAbsent failed: %v", err)
				}
				if created {
					mu.Lock()
					winners[key] = append(winners[key], value)
					mu.Unlock()
				}
			}()
		}
	}
	wg.Wait()

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	for key, won := range winners {
		if len(won) != 1 {
			t.Errorf("key-%d was created %d times", key, len(won))
			continue
		}
		if got, err := store.Get(fmt.Sprintf("key-%d", key)); err != nil || got != won[0] {
			t.Errorf("key-%d = %q, %v; want %q", key, got, err, won[0])
		}
	}
}
