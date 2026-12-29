# Development Guide

## Requirements

- Go 1.26 or newer. Current Bubble Tea v2 and `modernc.org/sqlite` releases declare this minimum.
- Make, and Git.
- Docker is optional. No default test needs it.
- No C compiler for normal builds (`CGO_ENABLED=0`). The race detector needs one.

CI runs the tests on Linux, macOS and Windows. If you can only run one of them, compile for the others with `make cross`, and check them with `GOOS=windows go vet ./...`.

## Commands

```bash
make build      # static binary in ./bin
make test       # unit and integration tests
make race       # tests with the race detector
make check      # formatting, vet, tests
make test-docker  # optional; creates and stops its own container
make cross      # compile for all target platforms (add -j to run in parallel)
make vuln       # known-vulnerability check; needs network access
```

If `make vuln` reports a standard library issue, your Go patch release is probably out of date. Update Go, or run `GOTOOLCHAIN=go1.27.5 make vuln` (or a newer patch).

## Releasing

1. Update `main`, and check that CI passed.
2. Create and push a tag: `git tag -s v1.2.3 -m v1.2.3 && git push origin v1.2.3`.
3. The Release workflow tests the tag, builds the archives, tries them on clean Linux, macOS and Windows machines, signs them, and creates a **draft** release.
4. Check the draft and publish it. Never move or reuse a published tag.

The same packaging runs on pull requests, without signing or publishing. `.github/smoke.sh <program>` can also be run locally.

## Conventions

- Standard Go formatting and naming. Comment exported identifiers.
- Wrap errors with context (`fmt.Errorf("read config: %w", err)`). Use sentinel or typed errors only when a caller branches on them.
- Handle an error once: return it or log it, not both.
- Log with an injected `*slog.Logger` to stderr. Never log bodies, header values or secrets.
- Pass `context.Context` first. Inject clocks and random sources where tests need them.
- Tests use port 0, temporary directories and processes they started. They never touch the developer's real config, database or containers.

## Dependencies

Before adding one, record maintenance, adoption, licence, security history, size, and why the standard library is not enough. Significant choices need an ADR.

| Dependency | Checked version | Purpose | Added in |
|---|---|---|---|
| `github.com/spf13/cobra` | v1.10.2 | CLI | M1 |
| `go.yaml.in/yaml/v3` | v3.0.6 | Config | M1 |
| `charm.land/bubbletea/v2` | v2.4.1 | TUI | M3 |
| `charm.land/lipgloss/v2` | v2.1.1 | Styling | M3 |
| `github.com/charmbracelet/x/term` | v0.2.2 | Terminal detection; already used by Bubble Tea | M3 |
| `modernc.org/sqlite` | v1.64.0 | Storage | M4 |
| `golang.org/x/sys` | v0.51.0 | Windows APIs | M6 |

Versions were current on 2026-12-29. Re-check them, and complete the licence and security review, when each is added.

## Decision records

Add `docs/decisions/NNNN-title.md` with context, decision and consequences. Do not rewrite an accepted record; supersede it.

## Definition of done

Behaviour implemented, tests written and actually run, `make check` passing, docs updated, and security effects considered against [SECURITY.md](SECURITY.md).
