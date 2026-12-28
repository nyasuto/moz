package kvstore

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestPutIfAbsent(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "shop.log"), true)

	steps := []struct {
		name     string
		before   func() error
		value    string
		existing string
		created  bool
	}{
		{"new key", nil, "first", "", true},
		{"existing key", nil, "second", "first", false},
		{"overwritten key", func() error { return store.Put("order", "third") }, "fourth", "third", false},
		{"deleted key", func() error { return store.Delete("order") }, "fifth", "", true},
		{"after compaction", store.Compact, "sixth", "fifth", false},
	}
	for _, step := range steps {
		if step.before != nil {
			if err := step.before(); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
		}
		existing, created, err := store.PutIfAbsent("order", step.value)
		if err != nil || existing != step.existing || created != step.created {
			t.Errorf("%s: got %q, %v, %v; want %q, %v", step.name, existing, created, err, step.existing, step.created)
		}
	}

	if _, created, err := store.PutIfAbsent("bad\tkey", "x"); err == nil || created {
		t.Errorf("invalid key: created = %v, error = %v", created, err)
	}
}

func TestPutIfAbsentHasOneWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.log")
	store, err := Open(path, CompactionConfig{Enabled: true, MaxFileSize: DefaultMaxFileSize, MaxOperations: 5, CompactionRatio: 0.5},
		StorageConfig{SyncWrites: false})
	if err != nil {
		t.Fatal(err)
	}

	const orders, senders = 20, 8
	winners := make([][]string, orders)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for order := range orders {
		for sender := range senders {
			wg.Add(1)
			go func() {
				defer wg.Done()
				value := fmt.Sprintf("sender-%d", sender)
				_, created, err := store.PutIfAbsent(fmt.Sprintf("order-%d", order), value)
				if err != nil {
					t.Errorf("PutIfAbsent failed: %v", err)
				}
				if created {
					mu.Lock()
					winners[order] = append(winners[order], value)
					mu.Unlock()
				}
			}()
		}
	}
	wg.Wait()

	// Let a running compaction finish before the directory is removed
	store.mu.Lock()
	store.compactionConfig.Enabled = false
	store.mu.Unlock()
	for {
		store.compactionMu.Lock()
		busy := store.isCompacting
		store.compactionMu.Unlock()
		if !busy {
			break
		}
		time.Sleep(time.Millisecond)
	}

	for order, won := range winners {
		if len(won) != 1 {
			t.Errorf("order-%d was created %d times", order, len(won))
			continue
		}
		if got, err := store.Get(fmt.Sprintf("order-%d", order)); err != nil || got != won[0] {
			t.Errorf("order-%d = %q, %v; want %q", order, got, err, won[0])
		}
	}
}
