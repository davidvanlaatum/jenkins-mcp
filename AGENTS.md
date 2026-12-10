## Agent Notes (Project Development)

### Project Architecture
- **`cmd/jenkins-mcp-server`**: Entry point. Sets up logging, loads config, and starts the server.
- **`internal/app`**: Orchestrates dependency injection (config, audit, jenkins clients) and server lifecycle.
- **`internal/mcpserver`**: Defines the MCP server, registers tools, and handles error normalization.
- **`internal/mcpclient`**: Owns upstream MCP SDK transport and discovery for Jenkins plugin tools. Keep SDK imports/types inside `internal/mcpserver` and `internal/mcpclient`, including tests; pass ordinary JSON and normalized errors to Jenkins API/tool packages.
- **`internal/tools/jenkins`**: Implements the tool handlers (business logic). This is the primary place for adding tool functionality.
- **`internal/jenkins/api`**: High-level Jenkins API logic, including tree-query construction and result parsing.
- **`internal/jenkins/client`**: Low-level HTTP client. Handles basic auth, Jenkins crumbs (CSRF), JSON decoding, and response size limits.
- **`internal/jenkins/model`**: Shared data structures used across the API and tool layers.
- **`internal/jenkins/urlx`**: Helpers for constructing Jenkins-specific URL paths safely.

### Branching, Reviews, and CI
- All code changes must be made on a feature branch using the pattern `feature/<short-name-or-issue-number>`.
- Before editing files, verify the current branch. If it is not already a task-specific feature branch for the requested work, create or switch to one; do not silently reuse an unrelated or generic feature branch.
- When the user says something to the effect of "pick up the next issue", treat it as a request to pick up the next GitHub issue: identify the next appropriate candidate issue, ask and resolve any necessary clarifying questions or status-workflow questions, then assign the issue to `davidvanlaatum` to indicate it is in progress and start work. Use issue assignment for this workflow; do not require a status label or GitHub Project.
- Code changes should be delivered through a merge request/pull request; do not merge directly into the default branch unless explicitly instructed.
- Pull request descriptions for issue-driven work should mention the issue they fix using a GitHub closing keyword such as `Fixes #23`.
- Create pull requests as ready for review by default; only create a draft pull request when the user explicitly asks for a draft.
- Do not push branches, create merge requests, merge, or close merge requests unless explicitly asked.
- Do not commit, amend commits, or force-push unless explicitly asked. Treat amending and force-pushing as exceptional; prefer new follow-up commits after a pull request exists unless the user specifically asks to amend/squash. For follow-up changes on an existing pull request, ask before updating the commit or branch unless the user has clearly requested that update.
- Keep changes scoped to the requested task and avoid unrelated refactors or drive-by fixes.
- When committing code changes, run relevant local validation first when practical.
- After committing code changes, check the triggered pipeline if possible unless explicitly asked not to.
- Documentation-only changes may skip pipeline checks unless the repository requires them.
- If validation or pipeline checks cannot be run, clearly state what was skipped and why.

### Release Workflow
- Use the [release number policy](docs/release.md#release-number-policy) to determine the candidate `vMAJOR.MINOR.PATCH` tag from the externally observable contract.
- Before selecting an exact version, preparing a release-specific change, creating a tag, or pushing a tag, confirm the intended version, release scope, and exact commit SHA with the user. Reconfirm if the target commit changes. Do not infer release authorization from completed work, green CI, or a request to update release documentation.
- Release tags trigger GitHub Actions and GoReleaser. Verify the approved tag does not already exist, and push it only after the user has explicitly authorized that exact tag and commit.

### Workflow: Adding a New Tool
1.  **Define Models:** Add request/response types and data structures in `internal/jenkins/model/model.go`.
2.  **Implement API Call:** Add the corresponding method to `internal/jenkins/api/api.go`. Use tree queries (`?tree=...`) whenever possible to minimize data transfer.
3.  **Implement Handler:** Add the tool handler and request/response types to `internal/tools/jenkins/tools.go`.
4.  **Register Tool:** Register the new tool in `internal/mcpserver/server.go`. Ensure you use the appropriate `readOnlyTool`, `additiveMutationTool`, or `destructiveMutationTool` helper.
5.  **Maintain Schemas:** Add `jsonschema` descriptions to every new or changed tool input and output field, including nested public response models. Keep schema descriptions accurate when behavior changes, and add/update contract tests for schema coverage when practical.
6.  **Update Documentation:** Update `docs/tools/jenkins.md` with the new tool details.
7.  **Update README:** Update the tool list and descriptions in `README.md`. **IMPORTANT:** All three locations (code, `docs/`, and `README.md`) must be kept in sync.

### Error Handling
- Use the `internal/errors` package for all domain-specific errors.
- Always use `apperrors.Wrap` to add context and machine-readable details.
- The `client.go` `classify` function maps HTTP status codes to internal `apperrors.Code` (e.g., 404 -> `CodeNotFound`).
- Errors returned to the MCP client are normalized and structured as JSON in the tool result.

### Testing & Regressions
- **Run all tests:** `./scripts/test.sh` or `go test ./...`.
- **Unit Tests:** Located alongside the code (e.g., `api_test.go`, `client_test.go`).
- **Integration Tests:** Use `mcp.NewInMemoryTransports()` for end-to-end tool testing in `server_test.go`.
- **Testdata:** Mocked Jenkins responses should be placed in `testdata/jenkins` and used for local verification when practical.
- **Assertions:** Use `github.com/stretchr/testify` assertion helpers in tests. Prefer per-test instances (for example, `r := require.New(t)`) over package-level calls that pass `t`, and use specific helpers such as `NoError`, `Len`, `Contains`, `NotNil`, `True`, `False`, and `Equal`. Use `True`/`False` for boolean values with a helpful message, but avoid using them for comparisons when a more specific helper (for example, `Equal`, `Len`, `Greater`, or `Contains`) communicates the failure better.
- **Contexts:** Use `t.Context()` as the base context in tests instead of `context.Background()`.
- When fixing a regression and adding a new test, prefer writing the regression test first when practical.
- Run the new regression test first to confirm it reproduces the bug before applying the fix.
- After the fix, rerun the relevant tests to confirm the regression is resolved.
- Plugin Replay scheduling must preserve original loaded-script names, while public override keys retain the normalized native-form identifiers. Only confirmed endpoint/tool absence permits native scheduling fallback; a scheduling error or malformed result must never cause an automatic retry or second scheduling request. Resolve plugin replays through the returned queue id rather than predicting a build number.
- For Replay retrieval changes, validate plugin and HTML backends against real Jenkins when practical, including loaded-script overrides and identical source content, sizes, and digests. Match HTML textarea parsing by ignoring exactly one initial line feed while preserving source whitespace.
- Pipeline input responses must target an exact currently pending input ID returned by Jenkins (which may capitalize configured IDs). Require explicit values for every supported parameter, preserve Jenkins submitter authorization/identity, omit defaults, and redact submitted values even from opt-in MCP payload logs. Never retry an uncertain input mutation or substitute another pending input automatically.
- Jenkins wfapi node describe can return HTTP 200 with JSON null or no identity for valid nodes (including labeled shell steps) whose logs remain available. Preserve native graph identity, edges, and pagination with per-node warnings and incomplete timing; log responses retain the requested node id and unknown status. Distinguish missing identity from a nonempty conflicting id, and preserve malformed JSON, transport, and authorization errors. Do not attach status or timings from ID-less metadata or cache it as terminal success.
- Pipeline stage `stageFlowNodes` has an upstream configurable child cap and omits block boundaries. Keep its graph completeness unknown unless verified independently; never infer completeness or definite truncation from node count or payload size. Complete graph retrieval must page the native graph inventory, preserve parent/join edges, report unavailable timing, and distinguish page/byte limits from upstream omission. Native graph offset pagination requires a completed build because live parallel joins can reorder nodes.
- Pipeline wfapi stage listings may omit block steps such as locks. For build-scoped block-step inspection, discover node IDs through the exported `FlowGraphAction.nodes` build JSON tree, then request targeted wfapi node details; cap graph size and detail requests and report truncation. Do not infer node IDs or scrape HTML.
- When Jenkins API, URL, or UI behavior is uncertain, verify it against a real Jenkins instance whenever practical instead of guessing from assumed endpoint shapes. Prefer the existing Testcontainers integration fixture; when UI navigation matters, it is acceptable to start a temporary Jenkins test instance and use a browser to inspect the Jenkins UI and compare it with API responses.
- In sandboxed Codex environments, Go and golangci-lint may not be able to write their default caches under the user home directory. When validation fails with cache permission or missing cache-entry errors, rerun with writable caches such as `GOCACHE=/private/tmp/jenkins-mcp-gocache` and `GOLANGCI_LINT_CACHE=/private/tmp/jenkins-mcp-golangci-lint`.

### Coding Standards
- **Logging:** Use `log/slog` with `github.com/davidvanlaatum/dvgoutils/logging`. Attach the configured root logger during app startup with `WithLogger`, and retrieve it from the operation context with `FromContext`; do not store or pass logger dependencies through server/tool/client paths. When adding stable logging attributes for an operation, reattach the enriched logger with `WithLogger(ctx, FromContext(ctx).With(...))` so downstream calls inherit them. Pass contexts into methods performing operations; do not store a `context.Context` on an object. Contexts supplied to MCP sessions, Jenkins operations, and background update checks must carry a logger. In tests, use `testhandler.SetupTestHandler(t)` from dvgoutils directly; use its structured log assertions when inspecting attributes. Use custom text handlers only when testing log formatting or level filtering.
- **Utilities:** Review the documented `dvgoutils` features before writing custom logging, test-logger, or generic helper code. Reuse the existing helpers when their semantics fit; use `logging.Err` for logged errors and the test handler collector for attribute assertions.
- **Validation:** Use the `internal/validation` package for common Jenkins inputs like job paths and build numbers.
- **Schemas:** Treat MCP input and output schemas as part of the public contract. Tool request/response structs and shared models exposed through tool responses should include useful `jsonschema` descriptions for all JSON fields. Schema contract tests should assert schemas exist, are objects with properties, and describe their fields rather than only accepting whatever schema shape is present. Preserve the documented structured JSON error contract when changing tool schema or registration code.
- **Container Paths:** For files written by a containerized server but consumed by an MCP client on the host, distinguish the server/container path from the client-visible host path. Support and test both Unix and Windows path forms; do not rely on identical bind-mount paths as a cross-platform solution.
- **Agent Instruction Feedback:** When a user correction, bug, regression, or review comment reveals a reusable project-specific expectation that was missing or unclear in `AGENTS.md`, update `AGENTS.md` as part of the same change when the instruction is stable and broadly useful for future agents. Keep the new instruction scoped and actionable; do not add one-off preferences, transient task details, or overly broad rules.
- **Efficiency:**
    - For Pipeline builds, ALWAYS prefer stage-specific logs via `jenkins_get_pipeline_node_log`.
    - Watch guidance must prefer the configured wait default or longer host-supported waits. Recommend shorter windows only for known host deadlines or observed timeouts; do not assume a 30-second limit for unknown clients. Keep agent-facing server instructions, schemas, and documentation consistent.
    - Use bounded readers (`readBounded`) and response limits from `config.LimitsConfig`.
- **Stability:** Build and queue watchers use short IDs backed by a bounded process-local LRU cache. Expire snapshots after 30 minutes of inactivity with timer-driven cleanup, refreshing expiry on use. Preserve immutable snapshots, target and watcher-kind validation, and re-bootstrap guidance after idle expiry, eviction, or restart. Build waits default to completion or required input; stage-change wakeups require `waitFor: "change"`. When a wait suppresses intermediate changes, retain the latest successful observation separately from its comparison baseline for degraded/error fallbacks. Timeout responses omit snapshots while retaining the latest state in the cache; bootstrap and wakeup responses include snapshots.

### Critical Considerations
- **CSRF:** The HTTP client automatically handles crumbs. Do not implement manual crumb fetching in the API layer.
- **Mutations:** Jenkins-mutating tools must check `deps.Config.Mutations.Enabled` before proceeding. `jenkins_download_artifact` is a local file side-effect tool, not a Jenkins mutation; it is intentionally not gated by `mutations.enabled`, even though it is annotated as non-destructive instead of read-only because it writes to the configured local artifact directory.
- **Audit:** Emit audit events for all mutating operations using the `emit` helper in `tools.go`.
