# Configuration

Porthook works with no configuration file.

**Available now:** everything under `log`, `ports` and `webhook`. The other settings below are planned, and are rejected as unknown keys until the milestone that adds them.

## Precedence

Command-line flags, then `PORTHOOK_*` environment variables, then the config file, then defaults.

## Locations

| | Config | Data |
|---|---|---|
| Linux | `$XDG_CONFIG_HOME/porthook/config.yaml` or `~/.config/porthook/config.yaml` | `$XDG_DATA_HOME/porthook/` or `~/.local/share/porthook/` |
| macOS | `~/Library/Application Support/porthook/config.yaml` | `~/Library/Application Support/porthook/` |
| Windows | `%AppData%\porthook\config.yaml` | `%LocalAppData%\porthook\` |

`--config <file>` or `PORTHOOK_CONFIG` selects another file. Porthook does not search the current directory, because a cloned repository should not be able to change its behaviour.

Captured webhooks are in `webhooks.db` in the data directory.

Under `sudo`, the home directory may be root's. `ports` commands never write files, so they do not leave root-owned data behind.

## Settings

Values shown are the defaults, except the signature profile, which is an example.

```yaml
log:
  level: warn                # debug, info, warn, error

ports:
  common: [80, 443, 3306, 5432, 6379, 8000, 8080, 9000]
  stop_timeout: 10s
  docker: true

webhook:
  host: 127.0.0.1
  port: 4780
  response_status: 200
  max_body_size: 5MiB
  max_concurrent: 32
  drop_headers: [Cookie, Proxy-Authorization]
  redact_headers: []         # added to the built-in list
  retention:
    max_age: 168h
    max_requests: 1000
    max_total_size: 256MiB

replay:
  default_destination: ""    # empty means --to is required
  allowed_hosts: []          # exact host names; no wildcards
  timeout: 30s

signatures:                  # default: none
  stripe-local:
    scheme: stripe           # stripe or github
    secret_env: STRIPE_WEBHOOK_SECRET
```

## Environment variables

Milestone 1 supports `PORTHOOK_CONFIG` and `PORTHOOK_LOG_LEVEL`. Others are added explicitly and documented here. `NO_COLOR` and `DOCKER_HOST` keep their usual meanings; `DOCKER_HOST` is used only for local endpoints.

## Validation

- Unknown keys are errors that name the key and line, so typos do not pass silently.
- A missing default file is fine. A missing `--config` file is an error.
- Sizes use `B`, `KiB`, `MiB`, `GiB`, `KB`, `MB` or `GB`. Ages use `m`, `h` or `d`, such as `7d`.
- Webhook secrets are referenced by variable name. A literal `secret:` key is rejected.
- `retention` limits of `0` are rejected; use `unlimited` to disable one deliberately.
- `porthook config show` prints effective values and their sources.
