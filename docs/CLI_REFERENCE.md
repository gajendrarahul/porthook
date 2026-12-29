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
| 1 | Unexpected failure | `internal` |
| 2 | Invalid usage or configuration | `invalid_usage` |
