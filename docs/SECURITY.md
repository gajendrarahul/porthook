# Security Design

Status: draft for approval. These are requirements, not implemented protections. A vulnerability reporting address is needed before the first public release.

## What we protect

The user's running processes, the secrets and personal data inside captured webhooks, and the services reachable from the user's machine.

Porthook runs with the user's own rights. It cannot protect against another program already running as the same user, or against root.

## Threats

| # | Scenario | Required control |
|---|---|---|
| T1 | A PID is reused between display and stop | Re-verify identity through a process handle |
| T2 | A port has several owners, or Docker and the host disagree | Refuse until the user names one target |
| T3 | A script stops something unintended | `--yes` is required, never implies `--force`, never resolves ambiguity |
| T4 | A webhook, process name or container label contains terminal escapes | Escape control and bidirectional characters in all untrusted text |
| T5 | A replay reaches cloud metadata or an internal service | Destination policy below |
| T6 | DNS changes between check and connection | Resolve once, check every address, connect to a checked address |
| T7 | A destination redirects to an unsafe host | Never follow redirects |
| T8 | Credentials are replayed to an outside host | Strip credential headers off-machine unless `--send-credentials` |
| T9 | A tunnelled listener is flooded or sent huge bodies | Body, header, time, concurrency and storage limits |
| T10 | A web page posts to the localhost listener | Captures are inert data; the listener serves no stored data and sends no CORS headers |
| T11 | Another local user reads captures | 0700 directory and 0600 database, created with those modes |
| T12 | Secrets leak through logs, output or shared exports | Redact by default; never log bodies or header values |
| T13 | An exported command runs injected shell code | Strict quoting, tested by executing the output |
| T14 | A cloned repository changes the replay destination | Config is read only from the user's config directory or `--config` |
| T15 | A compromised dependency or release | Few dependencies, `govulncheck`, pinned Actions, checksums and signed releases |

## Process and container control

- Show name, PID, user, command and port before asking.
- Command lines can hold passwords. Show them in `inspect` and the confirmation, not in scan lists, and mask common secret-looking arguments.
- Never call `sudo` or request elevation. Explain what is missing.
- Processes are never killed without `--force` or its TUI equivalent. Docker kills a container that ignores a normal stop; the prompt says so.
- Access to the Docker socket is effectively root access. Porthook uses only three operations: ping, list and stop.

## Listener

- Binds to `127.0.0.1`. Any other bind address needs `--allow-remote` and prints a warning.
- Has no read, list or admin endpoint.
- A localhost listener becomes public when a tunnel points at it, so limits always apply.

## Replay destinations

Classification uses the resolved address, after unwrapping IPv4-mapped IPv6. Every resolved address must pass.

| Destination | Default |
|---|---|
| Loopback | Allowed |
| Private networks (RFC 1918, IPv6 ULA) and public addresses | Ask on a terminal; otherwise needs `--allow-host` or `replay.allowed_hosts` |
| Link-local, cloud metadata, multicast, unspecified, reserved | Always blocked |

- Only `http` and `https`. URLs containing credentials are rejected.
- Nothing in a captured request, including its `Host`, can choose the destination.
- TLS certificates are always verified.
- The address is looked up once. The connection goes to the address that was checked, even if DNS changes.
- Captured signature headers are sent, because they are only proof for one body. Other credential headers stay on this machine unless `--send-credentials` is used. A secret in the URL is sent, with a warning.

## Sensitive data

Redacted in output and exports: `Authorization`, `Cookie`, `Set-Cookie`, `Proxy-Authorization`, common API-key and token headers, signature headers, and names the user configures. Query parameters with names such as `token` or `key` are redacted too. Bodies are not automatically redacted, because partial redaction would give false confidence. Exports warn about this.

`Cookie` and `Proxy-Authorization` are not stored by default. The capture records which headers were dropped. See [ADR 0006](decisions/0006-captured-secrets.md).

The database is not encrypted. Disk encryption is the right protection for a lost device. `secure_delete` and a WAL checkpoint after purge reduce leftovers but cannot guarantee erasure on SSDs or from backups.

## Verification before 1.0

Each threat above must map to at least one automated test, or a written explanation of why it cannot be tested.
