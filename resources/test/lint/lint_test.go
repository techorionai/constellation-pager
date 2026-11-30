// Package lint tests the depguard rules of .golangci.yml.
package lint_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const module = "github.com/techorionai/constellation-pager"

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	err := os.WriteFile(path, []byte(content), 0o600) //nolint:gosec // A test.
	if err != nil {
		t.Fatal(err)
	}
}

// golangciVersion is the version of golangci-lint that the lint job of
// constellation-ci uses. The test runs the same version when the tool is not
// on the path. The unit and integration jobs of the CI do not install the tool.
const golangciVersion = "v2.15.0"

// linter returns the command that runs golangci-lint. It uses the tool on the
// path. If the tool is not on the path, it builds the pinned version with
// "go run", so that the test also runs in the CI. The test never skips.
func linter(t *testing.T) []string {
	t.Helper()
	if bin, err := exec.LookPath("golangci-lint"); err == nil {
		return []string{bin}
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("golangci-lint and go are not on the path: %v", err)
	}
	return []string{goBin, "run", "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@" + golangciVersion}
}

func lint(t *testing.T, dir string) (string, error) {
	t.Helper()
	args := append(linter(t), "run", "./...")
	cmd := exec.CommandContext(context.Background(), args[0], args[1:]...) //nolint:gosec // A test.
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// fakeModules are modules that the bad cases import. Each is a local module
// with a replace directive, so that the lint run needs no network.
var fakeModules = []struct{ module, version, pkg string }{
	{"github.com/jackc/pgx/v5", "v5.0.0", "pgx"},
	{"github.com/valkey-io/valkey-go", "v1.0.0", "valkey"},
}

// layout writes a module with a clean layout: one file in each layer.
func layout(t *testing.T) string {
	t.Helper()
	config, err := os.ReadFile("../../../.golangci.yml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".golangci.yml"), string(config))
	var requires, replaces strings.Builder
	for i, f := range fakeModules {
		local := "fake/m" + string(rune('a'+i))
		requires.WriteString("\t" + f.module + " " + f.version + "\n")
		replaces.WriteString("replace " + f.module + " => ./" + local + "\n")
		write(t, filepath.Join(dir, local, "go.mod"), "module "+f.module+"\n\ngo 1.27.4\n")
		write(t, filepath.Join(dir, local, "f.go"), "package "+f.pkg+"\n\n// A is a constant.\nconst A = 1\n")
	}
	gomod := "module " + module + "\n\ngo 1.27.4\n\nrequire (\n" + requires.String() + ")\n\n" + replaces.String()
	write(t, filepath.Join(dir, "go.mod"), gomod)
	write(t, filepath.Join(dir, "internal/domain/d.go"), "package domain\n\n// D is a constant.\nconst D = 1\n")
	write(t, filepath.Join(dir, "internal/ports/p/p.go"),
		"package p\n\nimport \""+module+"/internal/domain\"\n\n// P is a constant.\nconst P = domain.D\n")
	write(t, filepath.Join(dir, "internal/app/a/a.go"),
		"package a\n\nimport (\n\t\""+module+"/internal/domain\"\n\t\""+module+"/internal/ports/p\"\n)\n\n// A is a constant.\nconst A = domain.D + p.P\n")
	write(t, filepath.Join(dir, "internal/adapters/postgres/p.go"), "package postgres\n\n// B is a constant.\nconst B = 1\n")
	write(t, filepath.Join(dir, "internal/adapters/valkey/v.go"), "package valkey\n\n// V is a constant.\nconst V = 1\n")
	write(t, filepath.Join(dir, "internal/handlers/http/h.go"),
		"package http\n\nimport \""+module+"/internal/app/a\"\n\n// H is a constant.\nconst H = a.A\n")
	return dir
}

// U1: the depguard rules pass for a clean layout. Each import that the rules
// refuse gives a failure from depguard: a domain file that imports the pgx
// driver, a port that imports the Valkey client, an app file that imports
// net/http, and a handler that imports an adapter. The adapter rules fail too.
func TestU1_DepguardRules(t *testing.T) {
	dir := layout(t)
	if out, err := lint(t, dir); err != nil {
		t.Fatalf("a clean layout must pass: %v\n%s", err, out)
	}

	bad := []struct {
		name string
		path string
		src  string
	}{
		{
			"a domain file that imports the pgx driver", "internal/domain/d.go",
			"package domain\n\nimport \"github.com/jackc/pgx/v5\"\n\n// D is a constant.\nconst D = pgx.A\n",
		},
		{
			"a port that imports the Valkey client", "internal/ports/p/p.go",
			"package p\n\nimport \"github.com/valkey-io/valkey-go\"\n\n// P is a constant.\nconst P = valkey.A\n",
		},
		{
			"an app file that imports net/http", "internal/app/a/a.go",
			"package a\n\nimport \"net/http\"\n\n// A is a constant.\nconst A = http.StatusOK\n",
		},
		{
			"a handler that imports an adapter", "internal/handlers/http/h.go",
			"package http\n\nimport \"" + module + "/internal/adapters/postgres\"\n\n// H is a constant.\nconst H = postgres.B\n",
		},
		{
			"an adapter that imports the application layer", "internal/adapters/postgres/p.go",
			"package postgres\n\nimport \"" + module + "/internal/app/a\"\n\n// B is a constant.\nconst B = a.A\n",
		},
		{
			"an adapter that imports another adapter", "internal/adapters/valkey/v.go",
			"package valkey\n\nimport \"" + module + "/internal/adapters/postgres\"\n\n// V is a constant.\nconst V = postgres.B\n",
		},
	}
	for _, tc := range bad {
		clean, err := os.ReadFile(filepath.Join(dir, tc.path)) //nolint:gosec // A test.
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, tc.path), tc.src)
		out, err := lint(t, dir)
		write(t, filepath.Join(dir, tc.path), string(clean))
		if err == nil {
			t.Fatalf("%s must fail the lint\n%s", tc.name, out)
		}
		if !strings.Contains(out, "depguard") {
			t.Fatalf("the failure of %s must come from depguard\n%s", tc.name, out)
		}
	}
}
