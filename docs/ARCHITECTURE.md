# Architecture

Status: implemented. Contracts and algorithms are in [TDD.md](TDD.md).

## Overview

Porthook is a modular monolith: one binary, no daemon. Presentation layers call services; services depend on small interfaces for the operating system, Docker and storage.

```text
        cmd/porthook  (main: signals, exit code)
              |
        internal/cli  (Cobra commands, wiring)
         /    |     \
   output    tui     |          presentation
         \    |     /
   +----------+-------------+
   |                        |
 ports                   webhook        business logic
   |  \                  /  |   \
 osproc  docker     server store  replay, forward, signature, export
   |       |                |
  OS    Engine API        SQLite
```

## Packages

Each is created only in the milestone that needs it.

| Package | Responsibility | Milestone |
|---|---|---|
| `cmd/porthook` | Entry point only | 1 |
| `internal/cli` | Commands, flags, prompts, dependency wiring | 1 |
| `internal/config` | Load, merge, validate settings and paths | 1 |
| `internal/buildinfo` | Name and version, in one place | 1 |
| `internal/output` | JSON envelope, tables, untrusted-text sanitising | 1-2 |
| `internal/ports` | Port types, ownership correlation, stop workflow | 2-3 |
| `internal/ports/osproc` | Sockets, processes and signals per OS | 2-3 |
| `internal/docker` | Minimal Engine API client; `cli` adapts it to `ports` | 3 |
| `internal/tui` | Bubble Tea models | 3, 5 |
| `internal/view` | Requests and replays as safe text, shared by `cli` and `tui` | 5 |
| `internal/webhook` | Request types and redaction | 4 |
| `internal/webhook/server` | HTTP capture | 4 |
| `internal/webhook/store` | SQLite persistence, retention and migrations | 4 |
| `internal/webhook/replay` | Destination policy and sending | 5 |
| `internal/webhook/forward` | Queue and worker that send captures as they arrive | 1.1 |
| `internal/webhook/signature` | Verify and sign | 5 |
| `internal/webhook/export` | cURL commands | 5 |

### Changes from the proposed layout

- **No `internal/platform/{linux,darwin,windows}`.** OS code lives in `osproc` as `_linux.go`, `_darwin.go` and `_windows.go`, beside the interface it implements. See [ADR 0001](decisions/0001-modular-monolith-and-layout.md).
- **`docker` is top-level under `internal`**, so a future Docker module can reuse it without importing `ports`.
- **`scanner`, `process` and `actions` are merged into `ports`**, because they share the same types and would otherwise import one another.

## Rules

1. Dependencies point inwards: `cli`/`tui` -> services -> adapters' interfaces. Services never import `cli`, `tui` or `output`.
2. Interfaces are declared by the package that uses them.
3. `ports` and `webhook` do not import each other.
4. The CLI and TUI call the same service methods. Safety checks live in services, so neither can skip them.
5. No global mutable state. `cli` constructs dependencies and passes them in.
6. Every blocking operation takes a `context.Context`.
7. Every goroutine has an owner that waits for it to finish.

## Key flows

**Stop a port owner:** scan -> correlate -> choose one target -> display identity -> confirm -> re-verify identity -> signal -> wait -> re-scan and report.

**Capture:** accept -> enforce limits -> read exact bytes -> commit to SQLite -> respond to sender -> print a summary. A storage failure returns 503 so the sender retries.

**Replay:** load the immutable capture -> build a new request -> check the destination -> connect to the checked address -> record the attempt.

**Forward:** capture as above -> queue the ID -> one worker loads the capture -> replay it as above -> print the result.

## Process lifecycle

`main` creates a context cancelled by SIGINT or SIGTERM. The listener stops accepting, drains for up to 10 seconds, then closes the database. A second signal exits immediately.

## Extending Porthook

A new module adds a service package, a Cobra command and optionally a TUI view. There is no plugin system. Shared code is extracted when a second module needs it.

## Decisions

- [0001 Modular monolith and layout](decisions/0001-modular-monolith-and-layout.md)
- [0002 SQLite driver](decisions/0002-sqlite-driver.md)
- [0003 Docker client](decisions/0003-docker-client.md)
- [0004 Process termination](decisions/0004-process-termination.md)
- [0005 Replay destination policy](decisions/0005-replay-destination-policy.md)
- [0006 Captured secrets](decisions/0006-captured-secrets.md)
- [0007 Configuration format and sources](decisions/0007-configuration.md)
- [0008 Live forwarding](decisions/0008-live-forwarding.md)
