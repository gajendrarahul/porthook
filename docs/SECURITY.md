# Security Design

To report a vulnerability, see [SECURITY.md](../SECURITY.md) in the repository root.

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
| T10 | A web page posts to the localhost listener | The listener serves no stored data and sends no CORS headers. Captures are inert, and with `--forward-to`, requests with an `Origin` or `Sec-Fetch-Site` header are not forwarded |
| T11 | Another local user reads captures | 0700 directory and 0600 database, created with those modes |
| T12 | Secrets leak through logs, output or shared exports | Redact by default; never log bodies or header values |
| T13 | An exported command runs injected shell code | Strict quoting, tested by executing the output |
| T14 | A cloned repository changes the replay destination | Config is read only from the user's config directory or `--config` |
| T15 | A compromised dependency or release | Few dependencies, `govulncheck`, pinned Actions, checksums and signed releases |
| T16 | Someone who can reach the listener reaches the app behind `--forward-to`, which sees a request from its own machine | Off unless chosen for each run. A URL with a path limits it to that path; one without a path prints a warning |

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
- With `--forward-to`, the sender still gets only the listener's own answer. One request is forwarded at a time, and up to 1,000 wait. A destination that is the listener itself is refused.

## Replay destinations

These rules apply to `replay` and to every request sent by `listen --forward-to`.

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

## How each threat is tested

| # | Tests | What remains |
|---|---|---|
| T1 | `TestChangedIdentityIsNotSignalled`, `TestStopRefusesChangedTarget` | macOS has no process handles, so a PID reused within microseconds could still be hit |
| T2 | `TestChoose`, `TestHostAndContainerClaimSamePort`, `TestAmbiguityNamesEveryOwner` | - |
| T3 | `TestStopAsksFirst`, `TestStopRefusals`, `TestStopNeverEscalates`, `TestCriticalProcessIsProtected` | - |
| T4 | `FuzzClean`, `TestPortsNeutraliseTerminalEscapes`, `TestWebhookInspect`, `TestDetailHidesSecretsAndEscapes` | `--raw` output sent to a file or program is exact |
| T5 | `TestDestinationPolicy`, `TestApprovedReplay`, `TestDestinationIsCheckedForEachRequest`, `TestForwardRefusals` | A host that the user approved |
| T6 | `TestDNSChangeAfterCheck`, `TestProxyIsIgnored` | - |
| T7 | `TestRedirectIsNotFollowed`, `TestForwardDoesNotFollowRedirects` | - |
| T8 | `TestCredentialsStayLocal`, `TestApprovedReplay`, `TestSecretInURLIsNoticed`, `TestForwardKeepsCredentialsLocal` | Secrets in a body or URL are sent to an approved host |
| T9 | `TestBodyLimit`, `TestConcurrencyLimit`, `TestIncompleteBodyIsNotSaved`, `TestRetention`, `TestQueueIsBounded` | Time limits are fixed in `server.go` and not tested, because a test would take as long as they do. A flood can push older captures out of the history |
| T10 | `TestWebPageLearnsNothing`, `TestListenRefusesRemoteAddresses`, `TestBrowserRequestsAreNotForwarded` | A web page can still add captures while the listener runs. With DNS rebinding, it can send a `GET` without either header, which is forwarded |
| T11 | `TestPrivateFiles` | On Windows, access follows the user profile's own rules |
| T12 | `TestLogsHoldNoSecrets`, `TestExportHidesSecrets`, `TestRedactHeader`, `TestRedactTarget`, `TestMaskArgs` | Bodies are never redacted. Secrets with unusual names need `redact_headers` |
| T13 | `TestCurlReproducesRequest`, `FuzzQuote` | The command is for POSIX shells, not PowerShell or cmd |
| T14 | `TestWorkingDirectoryIsIgnored` | - |
| T15 | CI: `govulncheck`, `go mod tidy -diff`, archives tried on clean machines | The programs are not signed with an Apple or Microsoft certificate |
| T16 | `TestListenForwards`, `TestForwardToListenerIsRefused` | The app must verify signatures itself. A longer loop, such as an approved tunnel address that leads back to the listener, is not detected |
