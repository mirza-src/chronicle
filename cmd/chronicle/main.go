// Command chronicle turns AI-assisted tinkering into blog drafts.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/mirza-src/chronicle/internal/collector"
	"github.com/mirza-src/chronicle/internal/config"
	"github.com/mirza-src/chronicle/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "chronicle:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		usage()
		return nil
	}
	cmd, ok := commands[args[0]]
	if !ok {
		usage()
		return fmt.Errorf("unknown command %q", args[0])
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.StateDir)
	if err != nil {
		return err
	}
	defer st.Close()
	c := &collector.Collector{
		Cfg:   cfg,
		Store: st,
		Log:   slog.New(slog.NewTextHandler(os.Stderr, nil)),
	}
	return cmd.run(ctx, c, args[1:])
}
