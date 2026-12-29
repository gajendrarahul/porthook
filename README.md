# Porthook

**Your local development command center.**

> **Status: early development.** Only the foundation exists: `version`, `config` and shell completion. Port and webhook commands are not implemented yet.

Porthook is an open-source, local-first CLI/TUI, written in Go, for two everyday development problems:

1. **"Port already in use."** See which process or Docker container holds a port, and stop it safely.
2. **"I need that webhook again."** Capture webhooks locally, inspect them, and replay them against your app.

It needs no account, sends no telemetry, and works offline.

## Build from source

Requires Go 1.26 or newer and Make.

```bash
git clone https://github.com/gajendrarahul/porthook.git
cd porthook
make build
./bin/porthook version
```

## Planned usage

These commands do not work yet.

```bash
porthook ports                          # who is using common dev ports?
porthook ports inspect 3306             # full detail for one port
porthook ports stop 3306                # show the owner, ask, stop gracefully

porthook webhook listen                 # capture on 127.0.0.1:4780
porthook webhook list
porthook webhook replay <id> --to http://localhost:8000/api/webhooks/stripe
porthook webhook export <id> --format curl
```

To receive webhooks from the internet, point Cloudflare Tunnel, ngrok, or the Stripe CLI at the local listener. Porthook does not provide a tunnel.

## Principles

- **Safe by default.** Nothing is stopped without showing what it is and asking. The listener binds to localhost.
- **Honest output.** If Porthook cannot determine a port's owner, it says so and explains why.
- **Scriptable.** Commands that return data support `--json` with a versioned schema.

## Platforms

Linux comes first. macOS and Windows follow before 1.0. See [the platform strategy](docs/TDD.md#8-cross-platform-strategy).

## Documentation

- [Product requirements](docs/PRD.md)
- [Architecture](docs/ARCHITECTURE.md) and [decision records](docs/decisions/)
- [Technical design and CLI contracts](docs/TDD.md)
- [Security and threat model](docs/SECURITY.md)
- [CLI reference](docs/CLI_REFERENCE.md) for the commands that exist today
- [Configuration](docs/CONFIGURATION.md)
- [Roadmap](docs/ROADMAP.md)
- [Development guide](docs/DEVELOPMENT.md) and [contributing](CONTRIBUTING.md)

## License

[MIT](LICENSE)
