# 0001: Modular monolith and package layout

Status: accepted (implemented in Milestone 1)

## Context

The brief proposes separate `scanner`, `process`, `docker` and `actions` packages, and `platform/{linux,darwin,windows}` directories.

## Decision

Use one binary with service packages under `internal/`. Put OS-specific code in build-constrained files next to the interface it implements. Merge port scanning, matching and stopping into `ports`. Create packages only when needed.

## Consequences

- Each platform implementation is easy to compare with the others.
- There are fewer packages that exist only to share types.
- `ports` may need splitting later if it grows; that is a cheap internal change.
