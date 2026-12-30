# Roadmap

Each milestone starts only after the previous one is accepted.

## Milestone 1: Foundation

Status: complete.

Task breakdown:

1. Initialise Git and the Go module (`github.com/gajendrarahul/porthook`); add `LICENSE` and `.gitignore`.
2. Add `buildinfo`, a thin `main` with signal handling, and the root command.
3. Add exit-code mapping and error output, with tests.
4. Add `version`, in text and JSON, using the shared JSON envelope.
5. Add `config`: paths, defaults, strict YAML, precedence, validation, `config path` and `config show`.
6. Add `slog` setup to stderr with a configurable level.
7. Add the Makefile and a minimal GitHub Actions workflow: format, vet, race tests, vulnerability check, cross-compile.
8. Add `CLI_REFERENCE.md` for the commands that exist, `CONTRIBUTING.md`, and update the README.

Accepted when:

- `make check` and `make cross` pass locally; CI passes once a remote exists.
- `porthook version --json` matches its golden file.
- Unknown keys, bad values and a missing `--config` file exit with code 2 and a useful message.
- Flag, environment, file and default precedence is tested.
- No ports, Docker, TUI, SQLite or webhook code or dependencies are present.

## Milestone 2: Port inspector (Linux)

Status: complete.

Build order: `/proc` parsers, process lookup, `ports` service, text output, JSON output, untrusted-text sanitising.

Accepted when:

- IPv4, IPv6, TCP and UDP listeners started by tests are found with the correct PID.
- Another user's socket is shown with its user and a permission explanation, not hidden.
- Shared sockets list every holder.
- Escape sequences in process names are neutralised.
- The scan-time target is measured and recorded. Result on 2026-12-29 (WSL2, unprivileged, 500 processes, 30 runs): median 11 ms, maximum 28 ms, including startup. The target is 200 ms.

## Milestone 3: Port resolver

Status: complete.

Build order: Docker Desktop spike, Docker client, ownership matching, graceful stop, force stop, container stop, TUI.

Accepted when:

- A changed process identity prevents the signal.
- A process ignoring SIGTERM yields exit code 6 and stays alive until `--force` is chosen.
- The host/container 3306 case is reported as two claims, and `stop` refuses to guess.
- Every command works with Docker absent, stopped or denied.
- The TUI has empty, loading, error and confirmation states and uses the same services as the CLI.

A Linux-only `v0.1` pre-release is recommended here to get early feedback.

## Milestone 4: Webhook catcher

Status: complete.

Build order: store and migrations, capture handler, listener lifecycle, list/inspect, delete/purge, retention.

Accepted when:

- Random binary bodies round-trip byte for byte.
- A capture acknowledged with 200 survives killing the process immediately afterwards.
- Storage failure returns 503; an oversized body returns 413.
- Concurrent senders pass under the race detector while `list` runs in another process.
- Files have the required permissions, and a non-loopback bind needs `--allow-remote`.

## Milestone 5: Webhook replayer

Status: complete.

Build order: destination policy, replay engine, history, headers, signatures, export, webhook TUI.

Accepted when:

- Method and body match the capture, and the stored capture is unchanged.
- Redirects, DNS changes, mapped IPv6 and metadata addresses are covered by blocking tests.
- Stripe and GitHub signing match test vectors from their documentation.
- An expired Stripe signature is explained, and re-signing works.
- Exported cURL commands reproduce hostile header and body values exactly when executed.
- Secrets are absent from default output and exports.

## Milestone 6: Release preparation

Status: complete. Version 1.0.0 was released on 2026-12-30.

Build order: macOS and Windows spikes, implementations, platform CI, security review, GoReleaser, install docs.

Accepted when:

- Port and webhook features pass on real macOS and Windows runners, with limits documented.
- Every threat in SECURITY.md maps to a test or an explanation.
- Release archives have checksums and signatures, and a clean-machine install is verified.
- Documentation matches the shipped behaviour. Then tag `v1.0.0`.

## Version 1.1: Live forwarding

Status: complete. Released on 2026-12-30. See the [design](designs/live-forwarding.md).

## Later

Body editing, the Docker module, the Doctor module, then possible hosted services. None are designed in detail yet.
