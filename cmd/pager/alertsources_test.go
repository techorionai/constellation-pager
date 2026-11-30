package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/techorionai/constellation-pager/internal/domain"
)

const testToken = "pgi_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"

// U9 (plan 002): the arguments of the import command. A missing name, a bad kind,
// and a token with the wrong form give exit code 2 and a message with no token.
// A token file with LF or CRLF at the end gives the token with no LF and no CR.
func TestU9_ImportArguments(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	bad := write("bad", "pgi_secretvaluewithwrongform+\n")
	lf := write("lf", testToken+"\n")
	crlf := write("crlf", testToken+"\r\n")

	var gotToken string
	imp := func(_ context.Context, name string, kind domain.SourceKind, token string) (string, error) {
		gotToken = token
		return "created", nil
	}
	for _, tc := range []struct {
		name string
		args []string
		in   string
		want int
	}{
		{"no name", []string{"--kind", "grafana", "--token-file", lf}, "", 2},
		{"bad kind", []string{"--name", "grafana", "--kind", "alertmanager", "--token-file", lf}, "", 2},
		{"bad token", []string{"--name", "grafana", "--kind", "grafana", "--token-file", bad}, "", 2},
		{"bad token on stdin", []string{"--name", "grafana", "--kind", "grafana"}, "pgi_secretvaluewithwrongform+", 2},
		{"missing file", []string{"--name", "grafana", "--kind", "grafana", "--token-file", filepath.Join(dir, "none")}, "", 2},
		{"unknown flag", []string{"--nope"}, "", 2},
		{"LF", []string{"--name", "grafana", "--kind", "grafana", "--token-file", lf}, "", 0},
		{"CRLF", []string{"--name", "grafana", "--kind", "grafana", "--token-file", crlf}, "", 0},
		{"stdin", []string{"--name", "grafana", "--kind", "grafana"}, testToken + "\n", 0},
	} {
		gotToken = ""
		var stdout, stderr bytes.Buffer
		code := runImport(context.Background(), tc.args, strings.NewReader(tc.in), &stdout, &stderr, imp)
		if code != tc.want {
			t.Errorf("%s: exit code = %d, want %d (stderr: %s)", tc.name, code, tc.want, stderr.String())
		}
		for _, out := range []string{stdout.String(), stderr.String()} {
			if strings.Contains(out, "secretvalue") || strings.Contains(out, testToken) {
				t.Errorf("%s: the output has the token: %s", tc.name, out)
			}
		}
		if tc.want == 0 && gotToken != testToken {
			t.Errorf("%s: token = %q, want the token with no LF and no CR", tc.name, gotToken)
		}
		if tc.want == 2 && gotToken != "" {
			t.Errorf("%s: the import ran with a bad argument", tc.name)
		}
	}
}

// An error of the import gives exit code 1, and the command with no subcommand
// gives 2.
func TestImportFailure(t *testing.T) {
	imp := func(context.Context, string, domain.SourceKind, string) (string, error) {
		return "", os.ErrPermission
	}
	var stdout, stderr bytes.Buffer
	args := []string{"--name", "grafana", "--kind", "grafana"}
	if code := runImport(context.Background(), args, strings.NewReader(testToken), &stdout, &stderr, imp); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if code := runAlertSources(nil, strings.NewReader(""), &stdout, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if code := run([]string{"alert-sources", "other"}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}
