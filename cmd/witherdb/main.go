package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/beastgotfried/witherdb/internal/cli"
	"github.com/beastgotfried/witherdb/internal/config"
	"github.com/beastgotfried/witherdb/internal/daemon"
	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/httpapi"
	"github.com/beastgotfried/witherdb/internal/integration"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		var exit *cli.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.Code)
		}
		if errors.Is(err, integration.ErrBlocked) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if errors.Is(err, cli.ErrBlocked) {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, gate.Redact(err.Error(), 4096))
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return serve(args)
	}
	switch args[0] {
	case "init":
		if len(args) != 1 {
			return errors.New("usage: witherdb init")
		}
		return initProject()
	case "integration":
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		return integration.Run(args[1:], os.Stdin, os.Stdout, exe)
	case "hook":
		return hook(args[1:], os.Stdin, os.Stdout)
	case "cleanup":
		return cleanupCommand(args[1:])
	case "migrate", "project", "doctor":
		return setup(context.Background(), args)
	case "serve":
		return serve(args[1:])
	case "mcp":
		if len(args) != 1 {
			return errors.New("usage: witherdb mcp")
		}
		return serveMCP()
	case "daemon":
		return daemonCommand(args[1:])
	case "help", "-h", "--help":
		fmt.Print(cli.Usage())
		fmt.Println("  daemon start|status|stats|stop|run\n  serve [--address ADDRESS]\n  project add [directory]\n  cleanup [--days N] [--limit N] [--apply]\n  integration list|install|status|uninstall [HOST] [--dir PATH] [--dry-run]\n  hook HOST PHASE")
		return nil
	default:
		return cli.Run(context.Background(), args, os.Stdin, os.Stdout, operation)
	}
}

func daemonCommand(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: witherdb daemon start|status|stats|stop|run")
	}
	switch args[0] {
	case "start", "status", "stats", "stop", "run":
	default:
		return errors.New("usage: witherdb daemon start|status|stats|stop|run")
	}
	dir, err := daemon.RuntimeDir()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	switch args[0] {
	case "start":
		address, err := daemon.Start(ctx, dir)
		if err != nil {
			return err
		}
		fmt.Printf("witherd running at http://%s\n", address)
	case "stats":
		stats, err := daemon.Stats(ctx, dir)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(stats)
	case "status":
		address, err := daemon.Status(ctx, dir)
		if errors.Is(err, daemon.ErrNotRunning) {
			fmt.Println("witherd stopped")
			return nil
		}
		if err != nil {
			return err
		}
		fmt.Printf("witherd running at http://%s\n", address)
	case "stop":
		if err := daemon.Stop(ctx, dir); err != nil {
			return err
		}
		fmt.Println("witherd stopped")
	case "run":
		return daemon.Run(ctx, dir)
	}
	return nil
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
