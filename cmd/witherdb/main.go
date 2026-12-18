package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/beastgotfried/witherdb/internal/config"
	"github.com/beastgotfried/witherdb/internal/httpapi"
	"github.com/beastgotfried/witherdb/internal/mcp"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return serve(args)
	}
	switch args[0] {
	case "init":
		return initProject()
	case "serve":
		return serve(args[1:])
	case "mcp":
		return mcp.NewServer().ServeStdio(os.Stdin, os.Stdout)
	default:
		return fmt.Errorf("unknown command %q (use init, serve, or mcp)", args[0])
	}
}

func initProject() error {
	path, err := config.Init(".")
	if err != nil {
		return err
	}
	fmt.Printf("initialized %s\n", path)
	return nil
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	address := flags.String("address", "", "HTTP listen address")
	if err := flags.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(".")
	if err != nil {
		return err
	}
	if *address != "" {
		cfg.Address = *address
	}
	if err := cfg.ValidateDatabase(); err != nil {
		return err
	}

	server := httpapi.New(cfg.Address)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- server.ListenAndServe() }()
	log.Printf("witherDB listening on %s", cfg.Address)

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	case err := <-errCh:
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
}
