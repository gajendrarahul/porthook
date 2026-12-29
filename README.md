# Porthook

**Your local development command center.**

> **Status: early development.** On Linux, Porthook shows which process or Docker container is using a port and can stop it. It also captures webhooks, replays them against your app, and exports them as `curl` commands.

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

## Usage

```console
$ porthook ports
PORT  PROTO  ADDRESS    PID   OWNER             USER
3306  tcp    127.0.0.1  -     (unknown)         mysql
5432  tcp    ::         -     container app-db  root
8000  tcp    127.0.0.1  2594  node              me

Nothing listening on: 80, 443, 6379, 8080, 9000
```

```bash
porthook ports scan --port 3000 --port 5173   # check specific ports
porthook ports scan --all                     # check every port
porthook ports inspect 8000                   # full detail for one port
porthook ports stop 8000                      # show the owner, ask, then stop it
porthook ports --json                         # for scripts
porthook tui                                  # ports and webhooks, interactively
```

Processes of other users are hidden unless you run Porthook with `sudo`.

```bash
porthook webhook listen                       # capture on 127.0.0.1:4780
porthook webhook list --search invoice.paid
porthook webhook inspect <id>                 # an ID can be shortened
porthook webhook replay <id> --to http://localhost:8000/api/webhooks/stripe
porthook webhook replay <id> --resign <name>  # with a new Stripe or GitHub signature
porthook webhook history <id>
porthook webhook export <id>                  # as a curl command
porthook webhook purge --older-than 7d
```

Captured requests, including credentials in their headers, are stored unencrypted in a database that only your user can read. They are deleted after 7 days by default. See [security](docs/SECURITY.md#sensitive-data).

Signing secrets are read from environment variables that you name in the [configuration](docs/CONFIGURATION.md). Replays to another machine need your approval.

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
