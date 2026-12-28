package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nyasuto/moz/internal/api"
)

func parse(args []string, env map[string]string) (options, error) {
	return parseOptions(args, func(name string) string { return env[name] }, io.Discard)
}

func TestParseOptions(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, []byte("file-key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	keyEnv := map[string]string{"MOZ_API_KEY": "key"}
	keyAuth := api.AuthConfig{APIKey: "key"}

	tests := []struct {
		name string
		args []string
		env  map[string]string
		want options
	}{
		{"defaults", nil, keyEnv,
			options{server: api.Config{Addr: "127.0.0.1:8080", DataPath: "moz.log", SyncWrites: true, Auth: keyAuth}}},
		{"port stays local", []string{"-port", "18080"}, keyEnv,
			options{server: api.Config{Addr: "127.0.0.1:18080", DataPath: "moz.log", SyncWrites: true, Auth: keyAuth}}},
		{"everything set", []string{"-addr", ":9000", "-data", "/srv/store.log", "-sync", "none"},
			map[string]string{"MOZ_USERNAME": "user", "MOZ_PASSWORD": "pw", "JWT_SECRET": "s", "MOZ_DATA_DIR": "/ignored"},
			options{server: api.Config{Addr: ":9000", DataPath: "/srv/store.log",
				Auth: api.AuthConfig{Username: "user", Password: "pw", JWTSecret: "s"}}}},
		{"data directory from environment", nil, map[string]string{"MOZ_API_KEY": "key", "MOZ_DATA_DIR": "/srv/moz"},
			options{server: api.Config{Addr: "127.0.0.1:8080", DataPath: "/srv/moz/moz.log", SyncWrites: true, Auth: keyAuth}}},
		{"key from file", nil, map[string]string{"MOZ_API_KEY_FILE": keyFile},
			options{server: api.Config{Addr: "127.0.0.1:8080", DataPath: "moz.log", SyncWrites: true, Auth: api.AuthConfig{APIKey: "file-key"}}}},
		{"demo", []string{"-demo"}, nil,
			options{demo: true, server: api.Config{Addr: "127.0.0.1:8080", DataPath: "moz.log", SyncWrites: true,
				Auth: api.AuthConfig{Username: "admin", Password: "password"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parse(tt.args, tt.env)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestParseOptionsErrors(t *testing.T) {
	emptyFile := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(emptyFile, []byte("\n"), 0600); err != nil {
		t.Fatal(err)
	}
	keyEnv := map[string]string{"MOZ_API_KEY": "key"}

	tests := []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"no credentials", nil, nil, "no credentials configured"},
		{"only a JWT secret", nil, map[string]string{"JWT_SECRET": "s"}, "no credentials configured"},
		{"demo with credentials", []string{"-demo"}, keyEnv, "-demo cannot be combined"},
		{"addr and port", []string{"-addr", ":1", "-port", "2"}, keyEnv, "either -addr or -port"},
		{"empty addr", []string{"-addr", ""}, keyEnv, "missing port"},
		{"addr without port", []string{"-addr", "8080"}, keyEnv, "missing port"},
		{"addr with empty port", []string{"-addr", "127.0.0.1:"}, keyEnv, "missing port"},
		{"empty port", []string{"-port", ""}, keyEnv, "missing port"},
		{"bad sync mode", []string{"-sync", "sometimes"}, keyEnv, "invalid -sync value"},
		{"stray argument", []string{"store.log"}, keyEnv, "unexpected argument"},
		{"value and file", nil, map[string]string{"MOZ_API_KEY": "key", "MOZ_API_KEY_FILE": emptyFile}, "not both"},
		{"missing file", nil, map[string]string{"MOZ_API_KEY_FILE": emptyFile + "x"}, "failed to read MOZ_API_KEY_FILE"},
		{"empty file", nil, map[string]string{"MOZ_API_KEY_FILE": emptyFile}, "MOZ_API_KEY_FILE is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parse(tt.args, tt.env)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestHelpIsNotAnError(t *testing.T) {
	var output strings.Builder
	_, err := parseOptions([]string{"-help"}, func(string) string { return "" }, &output)
	if !errors.Is(err, flag.ErrHelp) || !strings.Contains(output.String(), "MOZ_API_KEY") {
		t.Errorf("error = %v, output = %q", err, output.String())
	}
}
