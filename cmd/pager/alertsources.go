package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/techorionai/constellation-pager/internal/config"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/services"
)

// maxTokenFileBytes is the largest size that the command reads for a token. A
// token has 47 characters, so a larger input is not a token.
const maxTokenFileBytes = 1024

const importTimeout = 2 * time.Minute

// importFunc imports an alert source. It returns created, rotated, or unchanged.
type importFunc func(ctx context.Context, name string, kind domain.SourceKind, token string) (string, error)

// runAlertSources runs the command pager alert-sources. The only subcommand is
// import.
func runAlertSources(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "import" {
		_, _ = fmt.Fprintln(stderr, "usage: pager alert-sources import --name <name> --kind grafana [--token-file <path>]")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, importTimeout)
	defer cancel()
	return runImport(ctx, args[1:], stdin, stdout, stderr, importAlertSource)
}

// importAlertSource loads the config of the service and imports the source.
func importAlertSource(ctx context.Context, name string, kind domain.SourceKind, token string) (string, error) {
	cfg, err := config.Load()
	if err != nil {
		return "", fmt.Errorf("config error: %w", err)
	}
	return services.ImportAlertSource(ctx, cfg, name, kind, token)
}

// runImport reads the arguments and the token, and calls imp. An error of an
// argument gives the exit code 2. An error of the import gives 1. No message has
// the token.
func runImport(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, imp importFunc) int {
	name, kind, token, err := parseImport(args, stdin, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	result, err := imp(ctx, name, kind, token)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "alert source %s: %s\n", name, result)
	return 0
}

// parseImport reads the flags and the token. The token comes from the file, or
// from standard input if the flag --token-file is not set. The function deletes
// one LF or one CRLF at the end of the input.
func parseImport(args []string, stdin io.Reader, stderr io.Writer) (name string, kind domain.SourceKind, token string, err error) {
	fs := flag.NewFlagSet("alert-sources import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	nameFlag := fs.String("name", "", "name of the alert source")
	kindFlag := fs.String("kind", "", "kind of the alert source (grafana)")
	fileFlag := fs.String("token-file", "", "file with the token. The default is standard input")
	if err := fs.Parse(args); err != nil {
		return "", "", "", errors.New("the arguments are not valid")
	}
	if fs.NArg() > 0 {
		return "", "", "", errors.New("the command takes no argument without a flag")
	}
	if *nameFlag == "" {
		return "", "", "", errors.New("the flag --name is required")
	}
	kind = domain.SourceKind(*kindFlag)
	in := domain.SourceInput{Name: *nameFlag, Kind: kind, DefaultSeverity: domain.SeverityCritical}
	if v := in.Validate(); v != nil {
		return "", "", "", fmt.Errorf("the flag %s is not valid", flagOf(v.Fields[0].Field))
	}
	r := stdin
	if *fileFlag != "" {
		f, err := os.Open(*fileFlag)
		if err != nil {
			return "", "", "", errors.New("the token file cannot be opened")
		}
		defer func() { _ = f.Close() }()
		r = f
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxTokenFileBytes))
	if err != nil {
		return "", "", "", errors.New("the token cannot be read")
	}
	raw = bytes.TrimSuffix(raw, []byte("\n"))
	raw = bytes.TrimSuffix(raw, []byte("\r"))
	token = string(raw)
	if !domain.ValidToken(token) {
		return "", "", "", errors.New("the token has not the form of an intake token")
	}
	return *nameFlag, kind, token, nil
}

// flagOf gives the flag for a field of a source.
func flagOf(field string) string {
	if field == "/kind" {
		return "--kind"
	}
	return "--name"
}
