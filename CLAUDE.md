# Porthook

Local-first Go CLI/TUI that finds and stops whatever holds a port, and captures, inspects and replays webhooks. Module: `github.com/gajendrarahul/porthook`.

Read first: [roadmap](docs/ROADMAP.md) for the current milestone, [architecture](docs/ARCHITECTURE.md), [technical design](docs/TDD.md), [security](docs/SECURITY.md) and the [development guide](docs/DEVELOPMENT.md).

## Current state (2026-12-30)

- Milestones 1-5 are merged. Milestone 6 (release preparation) is on branch `milestone-6`, in pull request 6.
- All tests pass on Linux, macOS and Windows. Jobs on `macos-latest` were cancelled several times, in both workflows, because GitHub had no Apple silicon machine free. Branch `ci-once` tries `macos-15` instead, and checks each change once instead of twice; it has not run on GitHub yet.
- Signing and the draft release run only for a `v*` tag, so they have never been run. The Windows Arm archive is built but has never been run.

Next:

1. After the merge, check that `main` passes.
2. Open a pull request for `ci-once`, and check that its `macos-15` jobs get a machine.
3. The maintainer turns on private vulnerability reporting on GitHub; `SECURITY.md` depends on it.
4. Tag `v1.0.0`, only after the maintainer explicitly approves it.

Update this section when it changes.

## Working rules

- One milestone at a time, on its own branch and pull request. The maintainer merges. Do not start the next one without approval.
- Never tag or publish a release without explicit approval.
- Never credit an AI assistant in commits or pull requests: no `Co-Authored-By` and no "Generated with" lines.
- Commit with the name and email in this repository's local Git config, not the global ones. If they are not set, ask.
- This repository is public. Keep personal details, local paths and secrets out of it.
- Never stop processes or containers you did not start, including when testing `porthook ports stop`.
- Say tests passed only if you ran them. No placeholder features and no ignored failures.
- Prefer the standard library, and justify each new dependency. No telemetry, accounts, cloud services or tunnelling.
- Update the docs together with the behaviour they describe.

## Commands

```bash
make check build                          # formatting, vet, tests, and ./bin/porthook
make race                                 # needs a C compiler
make -j2 cross                            # compile for every platform
make vuln                                 # needs network access and a current Go patch release
GOOS=windows go vet ./...                 # also checks the tests; repeat with darwin
.github/smoke.sh "$PWD/bin/porthook"      # tries the real program with temporary data
```

## Code map

- `cmd/porthook`: entry point. `internal/cli` and `internal/tui`: interfaces, which share text through `internal/view`.
- `internal/ports`: port service. `internal/ports/osproc`: one implementation per system.
- `internal/docker`: read and stop containers over the local socket or named pipe.
- `internal/webhook`: domain types, with `server` (capture), `store` (SQLite), `replay`, `export` and `signature`.
- Services never import `cli`, `tui` or `output`. `cli.Env` injects dependencies.

## Easy to get wrong

- Results go to stdout; logs, prompts, warnings and errors go to stderr. JSON formats and exit codes are a stable contract, documented in `docs/CLI_REFERENCE.md`.
- Check a process's identity again immediately before signalling it, and never escalate to a kill without `--force`. Windows can only force.
- Replay must keep checking the address it actually connects to, must not follow redirects, and must not send credentials to other machines by default.
- Never log bodies, header values or secrets. Escape captured data before showing it in a terminal.
- A new threat or protection needs a row in the tables of `docs/SECURITY.md`, with its test.
