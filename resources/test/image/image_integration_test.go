//go:build integration

// Package image tests the container image of the service.
package image_test

import (
	"context"
	"crypto/rand"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/techorionai/constellation-pager/resources/test/testserver"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// buildImage builds the Dockerfile with the docker CLI. The Dockerfile uses
// --platform=$BUILDPLATFORM, which the legacy builder of the testcontainers
// library does not support. It returns the image tag.
func buildImage(ctx context.Context, t *testing.T, root string) string {
	t.Helper()
	tag := "pager-test:" + strings.ToLower(rand.Text())
	out, err := exec.CommandContext(ctx, "docker", "build", "-t", tag, root).CombinedOutput() //nolint:gosec // A test.
	if err != nil {
		t.Fatalf("docker build: %v: %s", err, out)
	}
	t.Cleanup(func() {
		_ = exec.CommandContext(context.Background(), "docker", "rmi", "-f", tag).Run() //nolint:gosec // A test.
	})
	return tag
}

// importContainer runs the image with the command alert-sources import and a
// token file. It returns the exit code and the output.
func importContainer(ctx context.Context, t *testing.T, env *testserver.Env, image string, vars map[string]string, token string) (int, string) {
	t.Helper()
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:    image,
			Networks: []string{env.NetworkName()},
			Env:      vars,
			Cmd:      []string{"alert-sources", "import", "--name", "grafana", "--kind", "grafana", "--token-file", "/token"},
			Files: []testcontainers.ContainerFile{{
				Reader: strings.NewReader(token + "\n"), ContainerFilePath: "/token", FileMode: 0o644,
			}},
			WaitingFor: wait.ForExit().WithExitTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if c != nil {
		t.Cleanup(func() { _ = testcontainers.TerminateContainer(c) })
	}
	if err != nil {
		t.Fatalf("run the import command: %v", err)
	}
	state, err := c.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Logs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(r)
	return state.ExitCode, string(out)
}

// I9: build the Dockerfile, run the image with PostgreSQL, Valkey, identity,
// and the events service, and run the healthcheck command. Then run the import
// command as a one-shot container 2 times with the same token (plan 002 I9).
func TestI9_Image(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	env, err := testserver.NewEnv(ctx)
	if err != nil {
		t.Fatalf("the test environment does not start: %v", err)
	}
	t.Cleanup(env.Close)

	image := buildImage(ctx, t, repoRoot(t))
	vars := env.ContainerEnv(t)
	app, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        image,
			ExposedPorts: []string{"8080/tcp", "9090/tcp"},
			Networks:     []string{env.NetworkName()},
			Env:          vars,
			WaitingFor:   wait.ForHTTP("/readyz").WithPort("9090/tcp").WithStartupTimeout(3 * time.Minute),
		},
		Started: true,
	})
	if app != nil {
		t.Cleanup(func() { _ = testcontainers.TerminateContainer(app) })
	}
	if err != nil {
		if app != nil {
			if r, lerr := app.Logs(ctx); lerr == nil {
				logs, _ := io.ReadAll(r)
				t.Logf("container logs: %.4000s", logs)
			}
		}
		t.Fatalf("start the image: %v", err)
	}

	info, err := app.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if user := info.Config.User; user != "65532" && user != "65532:65532" && user != "nonroot" {
		t.Fatalf("image user = %q, want UID 65532", user)
	}
	if len(info.Config.Entrypoint) != 1 || info.Config.Entrypoint[0] != "/pager" {
		t.Fatalf("entrypoint = %v", info.Config.Entrypoint)
	}

	// docker exec <container> /pager healthcheck exits with 0 when ready.
	code, _, err := app.Exec(ctx, []string{"/pager", "healthcheck"})
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("healthcheck exit code = %d, want 0", code)
	}

	// The healthcheck command in a container with no server exits with 1.
	probe, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:      image,
			Cmd:        []string{"healthcheck"},
			WaitingFor: wait.ForExit().WithExitTimeout(time.Minute),
		},
		Started: true,
	})
	if probe != nil {
		t.Cleanup(func() { _ = testcontainers.TerminateContainer(probe) })
	}
	if err != nil {
		t.Fatalf("run the healthcheck command: %v", err)
	}
	state, err := probe.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.ExitCode != 1 {
		t.Fatalf("healthcheck with no server: exit code = %d, want 1", state.ExitCode)
	}

	// The import command: the first run makes the source, the second run changes
	// nothing, and a token with the wrong form gives exit code 2.
	token := "pgi_" + strings.Repeat("A", 43)
	if code, out := importContainer(ctx, t, env, image, vars, token); code != 0 || !strings.Contains(out, "alert source grafana: created") {
		t.Fatalf("first import: exit code = %d, output = %s", code, out)
	}
	if code, out := importContainer(ctx, t, env, image, vars, token); code != 0 || !strings.Contains(out, "alert source grafana: unchanged") {
		t.Fatalf("second import: exit code = %d, output = %s", code, out)
	}
	if code, out := importContainer(ctx, t, env, image, vars, "pgi_bad"); code != 2 || strings.Contains(out, "pgi_bad") {
		t.Fatalf("import with a bad token: exit code = %d, output = %s", code, out)
	}
}
