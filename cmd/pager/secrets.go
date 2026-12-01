package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"syscall"

	"github.com/techorionai/constellation-platform-go/secrets"

	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/internal/services"
)

// defaultRewrapBatch is the default batch size of rewrap-secrets.
const defaultRewrapBatch = 100

// rewrapFunc runs the rewrap. The tests replace it.
type rewrapFunc func(ctx context.Context, batchSize int) (secrets.RewrapResult, error)

// rewrapFromEnv loads the config of the CLI and runs the rewrap.
func rewrapFromEnv(ctx context.Context, batchSize int) (secrets.RewrapResult, error) {
	cfg, err := config.LoadSecretsCLI()
	if err != nil {
		return secrets.RewrapResult{}, fmt.Errorf("config error: %w", err)
	}
	return services.RewrapSecrets(ctx, cfg, batchSize)
}

// runRewrapSecrets runs the command "rewrap-secrets". It wraps the data key of
// each secret with the current master key, and prints the counts. It returns 1
// if a record failed. The output never has a secret or a key.
func runRewrapSecrets(args []string, stdout, stderr io.Writer, rewrap rewrapFunc) int {
	fs := flag.NewFlagSet("rewrap-secrets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	batch := fs.Int("batch-size", defaultRewrapBatch, "number of records in one batch (1 to 1000)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 || *batch < 1 || *batch > 1000 {
		_, _ = fmt.Fprintln(stderr, "usage: pager rewrap-secrets [--batch-size N] (N is from 1 to 1000)")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	res, err := rewrap(ctx, *batch)
	_, _ = fmt.Fprintf(stdout, "rewrapped=%d conflicts=%d failed=%d\n", res.Rewrapped, res.Conflicts, res.Failed)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "rewrap-secrets failed: %v\n", err)
		return 1
	}
	if res.Failed > 0 {
		_, _ = fmt.Fprintln(stderr, "some records cannot be opened with any key. Do not delete the old key.")
		return 1
	}
	return 0
}
