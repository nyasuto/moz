package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/nyasuto/moz/internal/api"
	"github.com/nyasuto/moz/internal/kvstore"
)

const (
	defaultHost = "127.0.0.1"
	defaultPort = "8080"

	demoUsername = "admin"
	demoPassword = "password" // #nosec G101 - only accepted with -demo
)

const usageText = `moz-server - REST API server for Moz KV store

Usage:
  moz-server [options]

Options:
`

const credentialsText = `
Credentials (environment variables):
  MOZ_USERNAME, MOZ_PASSWORD  Username and password for POST /api/v1/login
  MOZ_API_KEY                 Key without expiry, sent as "Authorization: ApiKey <key>"
  JWT_SECRET                  Signs login tokens; if unset, tokens are only valid until a restart

Add _FILE to any of these names to read the value from a file instead,
for example MOZ_API_KEY_FILE=/run/secrets/moz-api-key.
`

type options struct {
	server api.Config
	demo   bool
}

// parseOptions reads the settings from the command line and the environment.
func parseOptions(args []string, getenv func(string) string, output io.Writer) (options, error) {
	flags := flag.NewFlagSet("moz-server", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.Usage = func() {
		_, _ = fmt.Fprint(output, usageText)
		flags.PrintDefaults()
		_, _ = fmt.Fprint(output, credentialsText)
	}

	addr := flags.String("addr", net.JoinHostPort(defaultHost, defaultPort),
		"Address to listen on; use :8080 to accept connections from other machines")
	port := flags.String("port", "", "Port to listen on at "+defaultHost+" (use -addr for other addresses)")
	dataPath := flags.String("data", filepath.Join(getenv("MOZ_DATA_DIR"), kvstore.LogFileName),
		"Path to the data file, which only one server can use at a time; its directory must exist")
	sync := flags.String("sync", "always",
		"When to flush writes to disk: always (before reporting success) or none (left to the OS)")
	demo := flags.Bool("demo", false,
		fmt.Sprintf("Accept the public login %s/%s, for trying out only", demoUsername, demoPassword))

	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected argument: %s", flags.Arg(0))
	}
	set := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })

	opts := options{demo: *demo, server: api.Config{Addr: *addr, DataPath: *dataPath}}

	if set["port"] {
		if set["addr"] {
			return options{}, errors.New("use either -addr or -port, not both")
		}
		opts.server.Addr = net.JoinHostPort(defaultHost, *port)
	}

	if _, port, err := net.SplitHostPort(opts.server.Addr); err != nil {
		return options{}, fmt.Errorf("invalid address: %w", err)
	} else if port == "" { // Would listen on a random port
		return options{}, fmt.Errorf("invalid address %q: missing port", opts.server.Addr)
	}

	switch *sync {
	case "always":
		opts.server.SyncWrites = true
	case "none":
	default:
		return options{}, fmt.Errorf("invalid -sync value %q: use always or none", *sync)
	}

	auth, err := loadAuth(getenv, *demo)
	if err != nil {
		return options{}, err
	}
	opts.server.Auth = auth
	return opts, nil
}

func loadAuth(getenv func(string) string, demo bool) (api.AuthConfig, error) {
	var auth api.AuthConfig
	for _, setting := range []struct {
		name string
		dest *string
	}{
		{"MOZ_USERNAME", &auth.Username},
		{"MOZ_PASSWORD", &auth.Password},
		{"MOZ_API_KEY", &auth.APIKey},
		{"JWT_SECRET", &auth.JWTSecret},
	} {
		value, err := envOrFile(getenv, setting.name)
		if err != nil {
			return api.AuthConfig{}, err
		}
		*setting.dest = value
	}

	configured := auth.Username != "" || auth.Password != "" || auth.APIKey != ""
	if demo {
		if configured {
			return api.AuthConfig{}, errors.New("-demo cannot be combined with configured credentials")
		}
		auth.Username, auth.Password = demoUsername, demoPassword
		return auth, nil
	}
	if !configured {
		return api.AuthConfig{}, errors.New(
			"no credentials configured: set MOZ_USERNAME and MOZ_PASSWORD, or MOZ_API_KEY (see -help), or use -demo to try it out")
	}
	return auth, nil
}

// envOrFile returns the variable called name, or the contents of the file that
// name_FILE points to without the trailing line break.
func envOrFile(getenv func(string) string, name string) (string, error) {
	value, path := getenv(name), getenv(name+"_FILE")
	if path == "" {
		return value, nil
	}
	if value != "" {
		return "", fmt.Errorf("set either %s or %s_FILE, not both", name, name)
	}

	data, err := os.ReadFile(path) // #nosec G304 G703 - path chosen by the operator
	if err != nil {
		return "", fmt.Errorf("failed to read %s_FILE: %w", name, err)
	}
	value = strings.TrimRight(string(data), "\r\n")
	if value == "" {
		return "", fmt.Errorf("%s_FILE is empty: %s", name, path)
	}
	return value, nil
}
