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
	"github.com/beastgotfried/witherdb/internal/daemon"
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
	case "daemon":
		return daemonCommand(args[1:])
	case "help", "-h", "--help":
		fmt.Println("Usage: witherdb [init | serve [--address ADDRESS] | mcp | daemon start|status|stop|run]\n\nDaemon commands manage the per-user witherd; run stays in the foreground.\nWITHERDB_RUNTIME_DIR overrides its private runtime directory (absolute path required).")
		return nil
	default:
		return fmt.Errorf("unknown command %q (use init, serve, mcp, or daemon)", args[0])
	}
}

func daemonCommand(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: witherdb daemon start|status|stop|run")
	}
	switch args[0] {
	case "start", "status", "stop", "run":
	default:
		return errors.New("usage: witherdb daemon start|status|stop|run")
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
