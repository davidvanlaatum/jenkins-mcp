# Operations

## Deployment Modes

The server is stdio-first for local IDE and agent integrations. Run it as a local binary or container process launched by an MCP client.

```bash
jenkins-mcp-server --config /path/to/config.json
```

For simple single-controller setups, environment variables are enough:

```bash
JENKINS_URL=https://jenkins.example.com \
JENKINS_USER=developer \
JENKINS_TOKEN=api-token \
jenkins-mcp-server
```

## Docker

Pull the latest published image, or replace `latest` with an exact published
release tag for reproducible client configuration:

```bash
docker pull ghcr.io/davidvanlaatum/jenkins-mcp:latest
```

Run with Jenkins credentials inherited from the host environment:

```bash
docker run --pull always --rm -i \
  -e JENKINS_URL \
  -e JENKINS_USER \
  -e JENKINS_TOKEN \
  ghcr.io/davidvanlaatum/jenkins-mcp:latest
```

The `-i` flag is required because the MCP server communicates over stdin and
stdout. Do not use `-t`, because terminal framing can corrupt stdio MCP messages.
When using the mutable `latest` tag, `--pull always` checks for a newer image
each time Docker starts the server. Omit it when using a pinned release tag if
you do not want Docker to check the registry on every launch.

To build the image locally instead:

```bash
docker build -t jenkins-mcp-server .
```

Run with a mounted config:

```bash
docker run --rm -i \
  -v "$PWD/examples/config/config.json:/config.json:ro" \
  -e JENKINS_MCP_CONFIG=/config.json \
  jenkins-mcp-server
```

### Docker MCP Client Configuration

For MCP clients that use the common `mcpServers` JSON format, configure Docker
as the stdio command. The client-provided environment is passed to the Docker
process, and each `-e` argument forwards that variable into the container:

```json
{
  "mcpServers": {
    "jenkins": {
      "command": "docker",
      "args": [
        "run",
        "--pull",
        "always",
        "--rm",
        "-i",
        "-e",
        "JENKINS_URL",
        "-e",
        "JENKINS_USER",
        "-e",
        "JENKINS_TOKEN",
        "ghcr.io/davidvanlaatum/jenkins-mcp:latest"
      ],
      "env": {
        "JENKINS_URL": "https://jenkins.example.com",
        "JENKINS_USER": "developer",
        "JENKINS_TOKEN": "replace-with-an-api-token"
      }
    }
  }
}
```

Use a client secret facility or environment interpolation instead of storing a
real Jenkins token in a shared configuration file when the client supports it.
Client configuration shapes differ, but the launched command and arguments are
the same. Restart the MCP client after changing its server configuration.

For file-based server configuration, mount the file read-only and pass its
container path:

```json
{
  "mcpServers": {
    "jenkins": {
      "command": "docker",
      "args": [
        "run",
        "--pull",
        "always",
        "--rm",
        "-i",
        "-v",
        "/absolute/host/path/config.json:/config.json:ro",
        "-e",
        "JENKINS_MCP_CONFIG=/config.json",
        "ghcr.io/davidvanlaatum/jenkins-mcp:latest"
      ]
    }
  }
}
```

Files written only inside an ephemeral `--rm` container disappear when the MCP
client stops it. To use `jenkins_download_artifact`, mount a host directory and
configure both the container write directory and the corresponding directory
visible to the MCP client. For a Unix-like host, add these arguments before the
image name:

```text
-v
/absolute/host/path/artifacts:/artifacts
-e
JENKINS_ARTIFACT_DIR=/artifacts
-e
JENKINS_ARTIFACT_CLIENT_DIR=/absolute/host/path/artifacts
```

The equivalent entries in a Windows MCP client JSON configuration are:

```json
[
  "-v",
  "C:\\Users\\developer\\jenkins-artifacts:/artifacts",
  "-e",
  "JENKINS_ARTIFACT_DIR=/artifacts",
  "-e",
  "JENKINS_ARTIFACT_CLIENT_DIR=C:\\Users\\developer\\jenkins-artifacts"
]
```

`jenkins_download_artifact` always reports the server/container path in
`download.path`. When `JENKINS_ARTIFACT_CLIENT_DIR` (or
`artifacts.clientDownloadDir`) is configured, it also reports the translated
host path in `download.clientPath`, using Windows path separators for Windows
drive or UNC paths. MCP clients should use `clientPath` when it is present.

On Linux, ensure the mounted directory is writable by the image user (UID
65532). On Docker Desktop, ensure the parent directory is shared with Docker.

Use the same mount pattern for an audit log or file-based server log. Container
users should update the configured image tag and recreate the container rather
than enable the binary self-update tool inside the image.

## Configuration

Configuration precedence is:

1. flags
2. environment variables
3. config file
4. defaults

When `--config` and `JENKINS_MCP_CONFIG` are unset, the server tries default config paths in order and loads the first one that exists. Unix-like systems use `$XDG_CONFIG_HOME/jenkins-mcp/config.json`, then `~/.config/jenkins-mcp/config.json`; Windows uses `%APPDATA%\jenkins-mcp\config.json`, then `%USERPROFILE%\AppData\Roaming\jenkins-mcp\config.json`. Missing optional default files are ignored; normal validation still requires a configured Jenkins controller from a file or environment variables.

Run `jenkins-mcp-server --init` to create a starter config file at the default location, or `jenkins-mcp-server --init --config /path/to/config.json` to choose the path. Existing files are not overwritten.

Useful environment variables:

- `JENKINS_MCP_CONFIG`: JSON config file path.
- `JENKINS_URL`: single default controller URL.
- `JENKINS_USER`: Jenkins username.
- `JENKINS_TOKEN`: Jenkins API token.
- `JENKINS_MUTATIONS`: set to `true` to enable mutating tools.
- `JENKINS_ARTIFACT_MAX_DOWNLOAD_BYTES`: maximum bytes per streamed artifact download; defaults to 268435456 (256 MiB). Must be a positive integer.
- `JENKINS_ARTIFACT_DIR`: server-local artifact download directory.
- `JENKINS_ARTIFACT_CLIENT_DIR`: optional corresponding artifact directory as seen by the MCP client; adds `download.clientPath` to download responses.
- `JENKINS_AUDIT_PATH`: JSONL audit path for mutating actions.
- `JENKINS_MCP_LOG_LEVEL`: log verbosity; set to `debug` to include redacted Jenkins request URLs.
- `JENKINS_LOG_CACHE_ENABLED`: set to `false` to disable the process-scoped progressive console-log disk cache. Default `true`.
- `JENKINS_LOG_CACHE_MAX_BYTES`: global byte bound for cached progressive console-log pages. Default `1073741824` (1 GiB).
- `JENKINS_WATCH_POLL_INTERVAL_MS`: Jenkins polling interval during build and queue watch long-polls in milliseconds. Default `3000`.
- `JENKINS_WATCH_DEFAULT_WAIT_TIMEOUT_MS`: default maximum duration for a build or queue watch call in milliseconds when the request omits `waitTimeoutMs`. Default `120000`.
- `JENKINS_WATCH_MAX_WAIT_TIMEOUT_MS`: maximum allowed `waitTimeoutMs` for build and queue watches in milliseconds. Default `900000`.
- `JENKINS_WATCH_MAX_CONSECUTIVE_FAILURES`: consecutive Jenkins poll failures tolerated before a build or queue watch returns an error. Default `3`.
- `JENKINS_MCP_UPDATE_CHECK`: set to `false` to disable periodic GitHub release checks. Default `true`.
- `JENKINS_MCP_UPDATE_REPOSITORY`: GitHub `owner/repo` used for release checks. Default `davidvanlaatum/jenkins-mcp`.
- `JENKINS_MCP_UPDATE_CHECK_INTERVAL_HOURS`: hours between release checks after startup. Default `24`.
- `JENKINS_MCP_SELF_UPDATE`: set to `true` to enable the `jenkins_update_server` MCP tool. Default `false`.
- `JENKINS_MCP_UPDATE_MAX_DOWNLOAD_BYTES`: maximum release archive or checksum bytes the self-updater will download. Default `268435456`.
- `JENKINS_MCP_PLUGIN_MODE`: `discover` (default) or `off`, overriding all controller `mcpPluginMode` settings. `off` forces Replay HTML retrieval without upstream MCP requests. Independent of plugin metadata discovery.
- `JENKINS_MCP_PLUGIN_DISCOVERY`: set to `false` to stop `jenkins_get_capabilities` from querying Jenkins `pluginManager`. Default `true`.

`jenkins_watch_build` and `jenkins_watch_queue_item` use `waitTimeoutMs` to bound one long-poll call, but the MCP host or client may enforce a shorter per-tool-call deadline. If the host cancels the call first, the server returns a structured `unavailable` error with a context deadline or cancellation message instead of a normal `watch.timedOut=true` response. Prefer omitting `waitTimeoutMs` to use the configured default (120000 ms / 2 minutes). For longer waits, request a window such as 300000 ms / 5 minutes when the host supports it, up to the configured maximum (900000 ms / 15 minutes by default). A longer window reduces repeated tool calls while still returning promptly on relevant state changes; Jenkins is polled every 3000 ms by default. Do not assume a 30-second host limit when it is unknown. Shorten `waitTimeoutMs` or `JENKINS_WATCH_DEFAULT_WAIT_TIMEOUT_MS` only for a known shorter host deadline or an observed host timeout, leaving time for Jenkins requests and response delivery. Repeat calls with the returned watch state.

The server checks the GitHub releases API at startup and periodically logs a warning when a newer release is available. The cached result is also returned by `jenkins_get_capabilities` under `updates`, so MCP clients and agents can surface it without reading process logs. When `updates.updateAvailable` is `true`, the response includes `updates.notificationHint` instructing agents to notify the user with the current version, latest version, and release URL. Release checks are best-effort: failures are logged at debug level and do not affect MCP requests. Disable this in network-restricted deployments:

```json
{
  "updates": {
    "enabled": false
  }
}
```

Run an explicit self-update from a shell with:

```bash
jenkins-mcp-server --self-update
```

The command uses the configured `updates.repository`, downloads the latest release archive for the current platform, verifies the published SHA-256 checksum, and then installs or stages the binary. Downloads are bounded by `updates.maxDownloadBytes` and fail before installation if the release archive or checksum asset is too large. On macOS and Linux it writes a verified temporary file beside the current executable and renames it over the current path. On Windows it stages `jenkins-mcp-server.exe.update` and a manifest beside the current executable; stop the IDE or MCP client and replace the executable manually with the staged file. In all cases, restart the IDE or MCP client before expecting the new version to be used.

The same behavior is available to MCP clients through `jenkins_update_server` only when explicitly enabled:

```json
{
  "updates": {
    "selfUpdateEnabled": true
  }
}
```

`jenkins_get_capabilities` normally queries Jenkins `pluginManager` to derive plugin-backed feature flags. This is optional and may be forbidden for normal Jenkins users. If plugin discovery fails, the controller remains available and the response includes a structured optional warning. Disable the query entirely in restricted deployments:

```json
{
  "capabilities": {
    "pluginDiscoveryEnabled": false
  }
}
```

## Jenkins Mutations

Jenkins-mutating tools are disabled by default. Enable them only for trusted deployments:

```json
{
  "mutations": {
    "enabled": true
  },
  "audit": {
    "path": "/var/log/jenkins-mcp/audit.jsonl"
  }
}
```

Jenkins permissions are still authoritative. The server does not bypass Jenkins authorization.

`jenkins_download_artifact` is not gated by `mutations.enabled` because it does not change Jenkins state. It writes downloaded artifacts to the configured local artifact directory and is annotated as non-destructive, not read-only, to reflect that local file side effect.

## Log and Response Limits

Large responses are bounded to keep MCP payloads useful:

- `limits.maxResponseBytes`: general response budget.
- `limits.logChunkBytes`: progressive log chunk budget.
- `limits.inlineBytes`: inline artifact budget.
- `artifacts.maxDownloadBytes`: maximum bytes streamed to disk per artifact download, default 268435456 (256 MiB). Downloads use a temporary file and replace the destination only on success; failed or oversized downloads remove the temporary file and preserve any existing destination. This budget is separate from inline and MCP response limits.

Use `jenkins_get_log` and `jenkins_tail_log` with cursors rather than requesting complete logs. Use `jenkins_watch_build` for status-only long-polling on build completion, Pipeline stage-state changes, or pending input-step changes.

### Progressive log cache

The server caches raw progressive console-log data in fixed 1 MiB pages inside a private temporary directory so overlapping `jenkins_get_log`, `jenkins_search_log`, and `jenkins_tail_log` calls do not repeatedly transfer the same large log ranges from Jenkins. Concurrent cache misses for the same controller, job, build, and page are coalesced into one Jenkins request. Full pages are treated as immutable historical bytes; the current partial page is refreshed after a short interval so running builds can continue to grow.

The cache is enabled by default with a global 1 GiB LRU bound:

```json
{
  "logCache": {
    "enabled": true,
    "maxBytes": 1073741824
  }
}
```

Use `JENKINS_LOG_CACHE_ENABLED=false` to disable it or `JENKINS_LOG_CACHE_MAX_BYTES` to change the byte bound. Evicted files are removed immediately, and the process cache directory is removed during normal server shutdown. The cache is not reused across restarts. Because files contain raw Jenkins console output, protect the host's temporary storage; the server creates the directory with mode `0700` and page files with mode `0600`.
