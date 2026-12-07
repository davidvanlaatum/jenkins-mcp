# Development

The project follows the package boundaries from the planning architecture:

- `cmd/jenkins-mcp-server`: thin process entrypoint.
- `internal/app`: dependency assembly.
- `internal/mcpserver`: inbound official Go MCP SDK adapter.
- `internal/mcpclient`: outbound official Go MCP SDK adapter for Jenkins plugin tools. It accepts controller HTTP policy and returns project-owned JSON/error values; SDK types stay inside the adapter.
- `internal/tools/jenkins`: tool contracts and orchestration.
- `internal/jenkins`: Jenkins HTTP client, endpoint adapters, and normalized models.

MCP SDK imports are restricted to these two adapters, including in tests. `scripts/check-boundaries.sh` enforces this boundary; Jenkins API and tool packages must not import SDK types.

Run validation with:

```bash
go test ./...
```

Integration tests use `testcontainers-go` to build and start a Jenkins LTS
controller configured with JCasC and Job DSL. Docker must be available for the
Docker-backed tests to run; when Docker is unavailable, the testcontainers
provider check skips those tests.

To exclude Docker-backed integration tests explicitly, use the `no_integration`
build tag:

```bash
go test -tags=no_integration ./...
```

## Mutation testing

CI runs Gremlins mutation testing as an informational baseline job. The workflow
uses `go-gremlins/gremlins-action@v2` to install the latest Gremlins release,
then runs it alongside resource monitoring that streams into the workflow logs.

The initial package scope is the whole module from the repository root with
`-tags=no_integration`. This avoids running Docker-backed integration tests while
still measuring the regular package surface. Packages without tests are included
in the informational baseline; Gremlins reports their mutants as not covered.
The GitHub Actions job has a 30 minute timeout, uses two Gremlins workers,
passes `-tags=no_integration`, and is marked `continue-on-error` while baseline
results are collected. Surviving mutations are visible in the workflow logs and
should be reviewed before deciding whether to add a blocking threshold.
Each mutant's test process group is limited to 2 GiB of resident memory to
contain mutations that allocate indefinitely. Gremlins terminates runs exceeding
that limit and reports them as `ERRORED`, which is included in the workflow logs.
These mutants count toward neither test efficacy nor mutator coverage. Resource
samples and kernel messages are also uploaded as artifacts when the runner can
complete the collection steps.

Run the same scope locally with:

```bash
go install github.com/go-gremlins/gremlins/cmd/gremlins@latest
gremlins unleash --tags=no_integration --workers=2 --test-cpu=1 --test-memory-limit=2G --timeout-coefficient=3 --output-statuses=lctve
```
