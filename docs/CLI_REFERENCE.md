# CLI Reference

This page covers only commands that exist today. Planned commands are in [TDD.md](TDD.md#1-cli-contract).

## Global flags

| Flag | Meaning |
|---|---|
| `--config <file>` | Read settings from this file. It must exist |
| `--json` | Write results, and errors, as JSON |
| `--log-level <level>` | `debug`, `info`, `warn` or `error`. Default `warn` |
| `-h`, `--help` | Show help |

Results go to stdout. Errors and logs go to stderr.

## Commands

### `porthook version`

Shows the version, commit, build date, Go version and platform. It does not read the configuration. With `--json`, `kind` is `version`; unknown `commit` and `date` values are empty strings.

### `porthook config path`

Shows which configuration file is used, whether or not it exists. With `--json`, `kind` is `config.path` and `data` has `path` and `source`.

### `porthook config show`

Shows effective settings and where each came from: `flag`, `environment`, `file` or `default`. With `--json`, `kind` is `config.show` and `data` has `file` and `settings`.

### `porthook ports` and `porthook ports scan`

The two are the same. They list TCP sockets that are listening and UDP sockets that are bound but not connected. Linux only for now; elsewhere they fail with `unsupported_platform`.

| Flag | Meaning |
|---|---|
| `-p`, `--port <n>` | Port to check. Repeat it, or separate ports with commas |
| `--all` | Check every port. Cannot be combined with `--port` |
| `--protocol <p>` | `tcp`, `udp` or `all`. Default `all` |

Without `--port` or `--all`, the `ports.common` setting is used. Finding nothing is still a success.

When several processes share a socket, the table shows the parent and how many more there are. When the owner cannot be determined, the process is `(unknown)` and the socket's user is still shown. Docker containers are not identified yet, so their ports usually appear as unknown and owned by root.

With `--json`, `kind` is `ports.scan`. `data.scope` records what was checked; `scope.ports` is empty with `--all`. Each entry in `data.listeners` has:

| Field | Meaning |
|---|---|
| `protocol`, `address`, `port` | The endpoint |
| `owner_kind` | `process` or `unknown` |
| `uid`, `user` | The socket's user. `user` is empty if the ID has no name |
| `processes` | `pid`, `parent_pid`, `name`, `executable`, `uid`, `user`, `started_at`. Unreadable text values are empty |
| `reason` | Why the owner is unknown: `permission_denied` or `no_visible_process`. Otherwise empty |

### `porthook ports inspect <port>`

Shows every socket and process on one port, including command lines. Accepts `--protocol`. Exits with code 3 if nothing is listening.

Values that look like passwords, tokens or keys are replaced with `***`. This is a best effort, so check before sharing the output.

With `--json`, `kind` is `ports.inspect`, and each process also has `command`, a list of arguments, when it can be read.

### `porthook completion <shell>`

Prints a completion script for `bash`, `zsh`, `fish` or `powershell`. Always plain text.

## JSON

```json
{
  "schema_version": 1,
  "kind": "config.path",
  "data": { "path": "/home/me/.config/porthook/config.yaml", "source": "default" },
  "warnings": []
}
```

Errors:

```json
{
  "schema_version": 1,
  "error": { "code": "invalid_usage", "message": "unknown command \"prots\" for \"porthook\"" }
}
```

With `--log-level debug`, stderr also contains log lines, so do not parse it as JSON at that level.

## Exit codes

| Code | Meaning | JSON error code |
|---|---|---|
| 0 | Success | - |
| 1 | Unexpected failure | `internal` or `unsupported_platform` |
| 2 | Invalid usage or configuration | `invalid_usage` |
| 3 | Nothing is listening on the inspected port | `not_found` |
