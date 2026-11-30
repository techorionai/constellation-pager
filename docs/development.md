# Development

## Commands

| Task | Command |
| ---- | ------- |
| Lint | `test -z "$(gofmt -l .)" && go vet ./... && golangci-lint run` |
| Unit tests | `go test -race ./...` |
| Integration tests | `TESTCONTAINERS_RYUK_CONNECTION_TIMEOUT=5m TESTCONTAINERS_RYUK_RECONNECTION_TIMEOUT=5m go test -race -tags=integration -timeout 40m ./...` |
| Generate the server code | `go generate ./...` |

The repository has no `Makefile`. The CI commands are the source of truth.

The option `-race` needs a C compiler. A machine with no compiler runs the tests without it. The CI runs them with `-race`.

The integration tests need Docker. They start PostgreSQL, Valkey, the identity image, and the events image. The first run pulls the images. Each integration test file has the build tag `integration`.

The two `TESTCONTAINERS_RYUK_*` variables keep the reaper container of testcontainers alive while the packages run in parallel processes.

## Code generation

`internal/handlers/http/gen/pager.gen.go` comes from `api/openapi/Constellation.Pager.openapi.yaml` with `oapi-codegen`. The CI runs `go generate ./...` and fails if the work tree changes.

## Update the contract

1. Copy these files from a release tag of `constellation-contracts` into `api/openapi/`:
   - `generated/openapi/Constellation.Pager.openapi.yaml`,
   - `services/pager/manifest.json` as `pager-manifest.json`,
   - `generated/event-types/pager.event-types.json` as `pager-event-types.json`.
2. Write the tag in `api/openapi/CONTRACTS_VERSION`.
3. Run `go generate ./...`.
4. Run the tests.

Do not change the copies by hand. A change goes into `constellation-contracts` first.

## Lint test

`resources/test/lint` runs `golangci-lint` on a small module with the rules of `.golangci.yml`. A clean layout must pass. These imports must fail with `depguard`:

- a domain file that imports `pgx`,
- a port that imports the Valkey client,
- an app file that imports `net/http`,
- a handler that imports an adapter.

The test never skips. If `golangci-lint` is not on the path, it runs the pinned version with `go run`.

## Dockerfile

The build stage uses `golang:1.27.4-alpine`. The final stage uses `gcr.io/distroless/static-debian12:nonroot`. Each image has a digest pin. The entry point is `/pager`. The container exposes the ports 8080 and 9090. The image workflow builds the image on each pull request and pushes it on a version tag.

## Fixtures of the tests

The package `resources/test/testserver` starts one network with:

- one PostgreSQL container with the databases `identity` and `events`, and one new database for each pager service,
- one Valkey container,
- the identity image `ghcr.io/techorionai/constellation-identity:0.10.1`,
- the events image `ghcr.io/techorionai/constellation-events:0.3.2`.

The clients file of identity has these clients:

| Client | App claim | Role | Use |
| ------ | --------- | ---- | --- |
| `pager` | `pager` | `events:producer` | The client of the service under test |
| `events` | `events` | None | The client of the events container |
| `reporter-svc` | `reporter` | `pager:reporter` | Sends alerts |
| `reporter2-svc` | `reporter2` | `pager:reporter` | Sends alerts as a second app |
| `responder-svc` | `responder` | `pager:responder` | Acknowledges and resolves alerts |
| `viewer-svc` | `viewer` | `pager:viewer` | Reads alerts |
| `admin-svc` | `admin` | `pager:admin` | Has all permissions |
| `reader-svc` | `reader` | `events:reader` | Reads the events catalog |
| `noroles-svc` | `noroles` | None | Has no role |

The service in a test connects to Valkey with an ACL user like the user of production. A test can use the default user with `WithDefaultValkeyUser`.

Each test server has its own consumer group on the stream of the events service (`pager.t<N>`, start ID `$`). The option `WithEventGroup` sets the group and the start ID. A test writes an event of the events service with `Env.PublishEvent`. The files in `resources/test/grafana/` are Grafana webhook requests in the documented format of version 1. They are not captures of a real Grafana.
