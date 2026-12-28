package main

import (
	"errors"
	"flag"
	"log"
	"os"

	"github.com/nyasuto/moz/internal/api"
)

func main() {
	opts, err := parseOptions(os.Args[1:], os.Getenv, os.Stdout)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatalf("Invalid configuration: %v", err)
	}
	if opts.demo {
		log.Printf("WARNING: running with the public demo login. Do not store real data.")
	}

	server, err := api.NewServer(opts.server)
	if err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}
	if err := server.Start(); err != nil {
		log.Fatalf("Failed to start server: %v", err)
	}
}
