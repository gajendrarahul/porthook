# Product Requirements

Status: implemented.

## 1. Problem and users

Developers running several local apps, databases and containers lose time to two problems: finding out what holds a port, and reproducing webhook deliveries. Today that means combining `ss`, `lsof`, `ps`, `docker ps`, a tunnel's inspector and hand-written `curl`.

Primary user: a web/backend developer on Linux (including WSL2) or macOS running a mix of host services and Docker Compose projects. Secondary user: someone scripting the same checks.

## 2. Goals

- Answer "what is using this port?" in one command, including whether it is a host process or a container.
- Resolve the conflict without risk of stopping the wrong thing.
- Capture a webhook once, then replay it as often as needed.
- Install as one binary, with no account or runtime dependency.

## 3. Non-goals

Public tunnelling, accounts, telemetry, cloud sync, paid features, plugins, production monitoring, and remote hosts.

## 4. MVP scope

"MVP" means Milestones 1-5 on Linux. macOS and Windows support is required for 1.0 (Milestone 6).

### Ports

- P1. Scan the default ports (80, 443, 3306, 5432, 6379, 8000, 8080, 9000), configured ports, `--port` values, or `--all`.
- P2. Show protocol, address, PID, process name, executable, user and start time where available.
- P3. Show container name, ID, image, mapping and Compose project for Docker-published ports.
- P4. Show unknown ownership as unknown, with the reason and a next step.
- P5. Stop a process gracefully. Force only through a separate explicit choice.
- P6. Stop a container explicitly.
- P7. Work without Docker.
- P8. Provide text, JSON and TUI interfaces.

### Webhooks

- W1. Listen on a configurable host and port. Default `127.0.0.1:4780`.
- W2. Store method, path, query, headers, exact body bytes, timestamp and ID.
- W3. List, filter, search, inspect and delete captures. Apply retention limits.
- W4. Replay to an explicit or configured destination, with header overrides and recorded history.
- W5. Export as cURL or JSON, redacted by default.
- W6. Verify and re-sign Stripe and GitHub signatures.
- W7. Browse and replay from the TUI.

### Out of the MVP

| Item | Where it goes |
|---|---|
| Live forwarding (`listen --forward-to`) | 1.1. See the [design](designs/live-forwarding.md) |
| Editing a body before replay | After 1.0. Needs clear signature behaviour |
| Remote Docker, TLS or SSH endpoints | On demand |
| Project-level config files | After a trust model exists |
| Docker and Doctor modules | After both initial modules are stable |

## 5. Gaps found in the original brief

These were missing or contradictory. The proposed resolution is reflected throughout these documents.

1. **Name collision (resolved).** The project was first called DevGuard, which is also the name of an OWASP Incubator project with its own CLI, [l3montree-dev/devguard](https://github.com/l3montree-dev/devguard). It was renamed to Porthook on 2026-12-29. Quick checks found no `porthook` package on Homebrew or npm. An unrelated small tunnelling project, `voiteco/porthook`, exists on GitHub. A proper trademark search is still needed before the first public release.
2. **Replay versus SSRF rules.** The brief asks to block loopback, but loopback is the main replay target. Resolution: allow loopback, gate everything else, always block link-local and metadata addresses. See [ADR 0005](decisions/0005-replay-destination-policy.md).
3. **Port 9000.** The example listener port is also a port Porthook checks for PHP-FPM. Resolution: default to 4780.
4. **`webhook replay <id>` without a destination** conflicts with "require explicit destination URLs". Resolution: it works only if the user configured `replay.default_destination`.
5. **Faithful replay versus storing few secrets.** See [ADR 0006](decisions/0006-captured-secrets.md).
6. **Expired signatures.** Stripe signatures carry a timestamp and Stripe's libraries reject old ones (five minutes by default). An untouched replay can therefore fail. Replay must explain this and offer `--resign`.
7. **Listener response.** The brief does not say what the sender receives. Resolution: configurable status, default 200, sent only after the capture is saved.
8. **Terminal injection.** Webhook data, process names and container names are untrusted text and may contain escape sequences. All of it must be sanitised.
9. **Service managers.** A process run by systemd may restart after being stopped. Porthook re-checks the port and reports this.
10. **Webhook TUI** had no milestone. It is now the last slice of Milestone 5.
11. **CI** was scheduled last. A small workflow belongs in Milestone 1.

## 6. Quality targets

These are targets to measure, not current results.

- Default port scan under 200 ms with 500 processes, excluding Docker; Docker lookup capped at 2 s.
- Captured body bytes are identical to those received, and to those replayed.
- No acknowledged webhook is missing from storage after a process crash.
- Release binary under 25 MB.
- No process or container is ever stopped without a confirmation or an explicit `--yes`.

## 7. Success signals

There is no telemetry, so success is judged from installs, issues, outside contributions and direct feedback.
