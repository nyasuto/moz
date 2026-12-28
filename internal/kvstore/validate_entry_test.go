package kvstore

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestPutAcceptsOnlyWhatCanBeReadBack(t *testing.T) {
	const key = "order"
	longest := strings.Repeat("x", maxEntrySize-len(key)-len("\t\n"))

	tests := []struct {
		name, key, value string
		valid            bool
	}{
		{"plain", key, "apple", true},
		{"tab in value", key, "apple\tpear", true},
		{"escaped newline", key, `{"note":"a\nb"}`, true},
		{"longest value", key, longest, true},
		{"one byte too long", key, longest + "x", false},
		{"newline in value", key, "apple\npear", false},
		{"trailing newline", key, "apple\n", false},
		{"newline in key", "a\nb", "apple", false},
		{"tab in key", "a\tb", "apple", false},
	}
	puts := map[string]func(*KVStore, string, string) error{
		"Put": (*KVStore).Put,
		"PutIfAbsent": func(kv *KVStore, key, value string) error {
			_, _, err := kv.PutIfAbsent(key, value)
			return err
		},
	}
	for putName, put := range puts {
		for _, tt := range tests {
			t.Run(putName+"/"+tt.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "shop.log")
				err := put(openTestStore(t, path, false), tt.key, tt.value)
				if !tt.valid {
					if !errors.Is(err, ErrInvalidEntry) {
						t.Errorf("error = %v, want ErrInvalidEntry", err)
					}
					if got := readFile(t, path); got != "" {
						t.Errorf("rejected entry was written: %q", got)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got, err := openTestStore(t, path, false).Get(tt.key); err != nil || got != tt.value {
					t.Errorf("after reopening: %d bytes, %v; want %d bytes", len(got), err, len(tt.value))
				}
			})
		}
	}
}

func TestAsyncPutRejectsInvalidEntryBeforeAcknowledging(t *testing.T) {
	t.Setenv("MOZ_DATA_DIR", t.TempDir())
	config := DefaultAsyncConfig()
	config.WALConfig.DataDir = t.TempDir()
	store, err := NewAsyncKVStore(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	result := store.AsyncPut("order", "apple\npear")
	if err := result.Wait(); !errors.Is(err, ErrInvalidEntry) {
		t.Errorf("error = %v, want ErrInvalidEntry", err)
	}
}
