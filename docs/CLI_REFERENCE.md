# CLI Reference

Commands, flags, JSON formats and exit codes on this page are stable within a major version.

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

The two are the same. They list TCP sockets that are listening and UDP sockets that are bound but not connected. They work on Linux, macOS and Windows; elsewhere they fail with `unsupported_platform`. `uid` is `null` on Windows, which also lists connected UDP sockets.

| Flag | Meaning |
|---|---|
| `-p`, `--port <n>` | Port to check. Repeat it, or separate ports with commas |
| `--all` | Check every port. Cannot be combined with `--port` |
| `--protocol <p>` | `tcp`, `udp` or `all`. Default `all` |
| `--no-docker` | Do not look for containers |

Without `--port` or `--all`, the `ports.common` setting is used. Finding nothing is still a success.

When several processes share a socket, the table shows the parent and how many more there are. When the owner cannot be determined, the process is `(unknown)` and the socket's user is still shown. Ports that Docker says it publishes, but that match no socket on this machine, are listed separately. If Docker cannot be reached, that is a warning, not a failure.

With `--json`, `kind` is `ports.scan`. `data.scope` records what was checked; `scope.ports` is empty with `--all`. Each entry in `data.listeners` has:

| Field | Meaning |
|---|---|
| `protocol`, `address`, `port` | The endpoint |
| `owner_kind` | `process`, `container` or `unknown` |
| `container` | `id`, `name`, `image` and Compose `project`, or `null` |
| `uid`, `user` | The socket's user. `user` is empty if the ID has no name |
| `processes` | `pid`, `parent_pid`, `name`, `executable`, `uid`, `user`, `started_at`, `service` (systemd). Unreadable text values are empty |
| `reason` | Why the owner is unknown: `permission_denied` or `no_visible_process`. Otherwise empty |

`data.published_without_listener` lists the unmatched Docker ports, each with `protocol`, `address`, `port` and `container`.

### `porthook ports inspect <port>`

Shows every socket and process on one port, including command lines. Accepts `--protocol`. Exits with code 3 if nothing is listening.

Values that look like passwords, tokens or keys are replaced with `***`. This is a best effort, so check before sharing the output.

With `--json`, `kind` is `ports.inspect`, and each process also has `command`, a list of arguments, when it can be read.

### `porthook ports stop <port>`

Shows the process or container using a port, asks, then stops it and checks the port again.

| Flag | Meaning |
|---|---|
| `--pid <n>` | Stop this process, when several use the port |
| `--container <name>` | Stop this container, by name or start of its ID |
| `--protocol <p>` | `tcp`, `udp` or `all`. Default `all` |
| `--timeout <d>` | How long to wait, such as `30s`. Default: the `ports.stop_timeout` setting |
| `--force` | End it immediately, without letting it clean up |
| `-y`, `--yes` | Do not ask. Required in scripts and with `--json` |

- **Processes** receive SIGTERM. If one has not exited in time, the command fails with code 6 and leaves it running. Only `--force` kills it. Windows cannot ask a process to exit, so there `--force` is required; without it, the command stops nothing and fails with `force_required`.
- **Containers** are stopped by Docker, which kills them if they have not exited within the timeout. This is Docker's normal behaviour, and the prompt says so.
- If a port has more than one owner, or the owner is hidden, nothing is stopped. `--yes` does not change that.
- Porthook refuses to stop the system's first process, Docker itself, and any process that is running the command, such as your terminal.
- If something takes the port again, for example because systemd restarted a service, the command succeeds with a warning and `port_free` is `false`.

With `--json`, `kind` is `ports.stop` and `data` has `port`, `process` or `container`, `forced`, `port_free`, `remaining` and `published_without_listener`.

### `porthook tui`

Opens the interactive screen. It needs a terminal.

| Key | Action |
|---|---|
| Up, Down, `k`, `j` | Move |
| Enter | Show details; Esc goes back |
| `s` | Stop, after confirmation |
| `f` | Force stop, after confirmation |
| `a` | Switch between common ports and all ports |
| `r` | Refresh |
| Tab | Switch between ports and webhooks |
| `q`, Ctrl+C | Quit |

On the webhook tab, the list updates by itself, and:

| Key | Action |
|---|---|
| `p` | Replay to `replay.default_destination`, after confirmation |
| `s` | The same, with a new signature. Needs exactly one matching profile whose secret is set |

When asked to confirm, only `y` means yes.

### `porthook webhook listen`

Captures every request sent to a local address until you press Ctrl+C. Point a tunnel at the address to receive webhooks from the internet.

| Flag | Meaning |
|---|---|
| `--host <address>` | Address to listen on. Default: the `webhook.host` setting |
| `--port <n>` | Port. `0` picks a free one. Default: the `webhook.port` setting |
| `--status <n>` | HTTP status to answer with, 200-599 |
| `--max-body <size>` | Largest body to accept, such as `5MiB` |
| `--allow-remote` | Allow an address that other machines can reach |
| `--forward-to <url>` | Also send each request to this URL, once it is saved |
| `--allow-host <host>` | With `--forward-to`: approve a host that is not your own machine. Repeatable |
| `--send-credentials` | With `--forward-to`: send credential headers to other machines too |

A request is answered only after it is safely on disk. Senders get 413 if the body is too large, and 503 with `Retry-After` if saving fails or too many requests arrive at once. Rejected requests are not stored.

Each capture is printed as one line. With `--json`, each line is an object whose `kind` is `webhook.captured`, with the same fields as an entry of `webhook list`.

**Forwarding.** `--forward-to` follows the same rules as [`webhook replay`](#porthook-webhook-replay-id) for the URL, approval, headers and redirects, and uses the `replay.allowed_hosts` and `replay.timeout` settings. `replay.default_destination` does not turn it on.

- The sender gets the listener's own answer, never the one from your app. A slow or stopped app does not affect capturing.
- Requests are sent one at a time, and each one is tried once. Send a failed one again with `webhook replay`. Every attempt is in `webhook history`.
- A URL without a path forwards every path, with a warning.
- Requests with an `Origin` or `Sec-Fetch-Site` header come from web pages. They are captured but not forwarded.
- Up to 1,000 requests can wait. After Ctrl+C the current one has 10 seconds to finish. The others are not sent, now or later, but stay captured.
- Failed forwards do not change the exit code of `listen`.

With `--json`, forwarding adds two kinds of line. `webhook.forwarded` has the same `data` as `webhook.replay`. `webhook.forward_skipped` has `request_id`, `message` and `reason`: `from_browser`, `queue_full`, `not_stored` (deleted before its turn, or unreadable) or `destination` (the lookup failed, or the address is now blocked or not approved).

### `porthook webhook list`

Lists captured requests, newest first.

| Flag | Meaning |
|---|---|
| `--method <m>` | Only this HTTP method |
| `--path <text>` | Only paths containing this text |
| `--since <age>` | Only the last part of history, such as `30m`, `12h` or `7d` |
| `--search <text>` | Text in the path, headers or body, matching case |
| `--limit <n>` | Show at most this many. Default 50 |

With `--json`, `kind` is `webhook.list`. `data.requests` entries have `id`, `received_at`, `method`, `host`, `target`, `content_type` and `size`. `data.more` is `true` if the limit hid some.

### `porthook webhook inspect <id>`

Shows one request. JSON bodies are indented for display; the stored body never changes. The ID can be shortened to any part that identifies one request.

| Flag | Meaning |
|---|---|
| `--raw` | Write only the exact body. Refused on a terminal if the body could disturb it |
| `--show-secrets` | Show credentials and signatures in headers and the query |

Credentials in headers and query parameters appear as `[redacted]`. **Bodies are not redacted.** With `--json`, `kind` is `webhook.inspect`, and `data.body` has `encoding` (always `base64`) and `data`.

Header names appear in their standard form (`X-Github-Event`), and the order of different headers is not kept.

`data.signature` is `null` if there is none. Otherwise it has `scheme`, `status` (`valid`, `invalid` or `unverified`), `expired`, `profile` and `signed_at`. A signature is checked against the profiles in the `signatures` setting whose environment variable is set.

### `porthook webhook replay <id>`

Sends a captured request again and shows the response. The capture never changes.

| Flag | Meaning |
|---|---|
| `--to <url>` | Destination. Default: the `replay.default_destination` setting |
| `--header 'Name: value'` | Set a header, replacing the captured one. Repeatable. Other users may see command lines, so avoid secrets here |
| `--remove-header <name>` | Leave out a header. Repeatable |
| `--resign <profile>` | Replace the signature, using a profile from the `signatures` setting |
| `--allow-host <host>` | Approve a host that is not your own machine. Repeatable |
| `--send-credentials` | Send credential headers to other machines too |
| `--timeout <duration>` | How long to wait. Default: the `replay.timeout` setting |

- A URL without a path gets the captured path and query. A URL with a path is used as it is, plus the captured query if it has none.
- Your own machine needs no approval. Other machines need an answer on the terminal, `--allow-host`, or the `replay.allowed_hosts` setting. There is no `--yes`. Some addresses are [always blocked](SECURITY.md#replay-destinations).
- Redirects are not followed, and proxy settings are ignored.
- Stripe signatures expire after five minutes, so an older request usually needs `--resign`.

With `--json`, `kind` is `webhook.replay`. `data` has `id`, `request_id`, `started_at`, `duration_ms`, `url`, `signature` (`original`, `resigned`, `overridden` or `none`), `overridden_headers`, `status`, `error`, `headers`, `body` and `body_truncated`. The first 64 KiB of a response are kept.

### `porthook webhook history <id>`

Shows the last 100 times a request was replayed or forwarded. They are deleted with it. With `--json`, `kind` is `webhook.history`, and each of `data.attempts` has the fields above. `status` is `null` if there was no response.

### `porthook webhook export <id>`

| Flag | Meaning |
|---|---|
| `--format curl\|json` | Default `curl`. The command is for POSIX shells |
| `--to <url>` | URL for the command. Default: `replay.default_destination`, or else the local listener |
| `--output <file>` | Write a new private file instead. Existing files are never replaced |
| `--include-secrets` | Keep credentials and signatures |

A binary or very long body does not fit in a command, so it needs `--output`, which also writes `<file>.body`. **Bodies are not checked for secrets.** `--json` is the same as `--format json`; its `kind` is `webhook.export`.

### `porthook webhook delete <id>...` and `porthook webhook purge`

`delete` removes the named requests. `purge` needs `--older-than <age>` or `--all`. Both ask first unless you add `--yes`. With `--json`, `data.deleted` is the number removed.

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
| 3 | Nothing is on that port, the chosen process or container is not, or no request has that ID | `not_found` |
| 4 | Not permitted, or the owner is hidden | `permission_denied`, `owner_unknown` |
| 5 | Not confirmed, or refused for safety | `cancelled`, `confirmation_required`, `ambiguous_target`, `protected`, `target_changed`, `ambiguous_id`, `remote_not_allowed`, `unsafe_output`, `force_required`, `destination_not_approved`, `destination_blocked`, `forward_loop` |
| 6 | The process did not exit in time and is still running, or a replay was not answered in time | `still_running`, `timed_out` |
| 7 | A replay was answered with a status other than 2xx. The result is still printed | `not_accepted` |
