# 0002: SQLite driver

Status: accepted (implemented in Milestone 4)

## Context

Go's standard library has no SQLite driver. We want static binaries that cross-compile easily.

| Driver | cgo | Minimal test binary | Modules linked |
|---|---|---|---|
| `modernc.org/sqlite` v1.64.0 | No | 6.6 MB | 8 |
| `github.com/ncruces/go-sqlite3` v0.39.1 | No | 8.2 MB | 4 |
| `github.com/mattn/go-sqlite3` v1.14.55 | Yes | Not measured | - |

Sizes are stripped linux/amd64 builds made on 2026-12-29 with Go 1.27.3. Both cgo-free drivers also compiled for linux/arm64, darwin/arm64, windows/amd64 and windows/arm64.

## Decision

Use `modernc.org/sqlite` through `database/sql`. It is the smaller of the two, and its version is past 1.0. `mattn` is ruled out by cgo.

## Consequences

- No C toolchain is needed for releases.
- SQLite translated to Go is typically slower than native SQLite. Our volume is small: with 1,000 stored requests of 4 KiB, saving one more took about 1.9 ms on the development machine.
- Only `webhook/store` imports the driver, so switching to `ncruces` stays practical.
