# 0006: Secrets in captured requests

Status: proposed. This default needs the project owner's explicit approval.

## Context

Faithful replay needs original headers, including `Authorization` and signatures. Storing fewer secrets is safer. Both cannot be fully satisfied.

## Decision

Store headers and bodies unmodified in a private, unencrypted database, except `Cookie` and `Proxy-Authorization`, which webhook senders rarely need. Record the names of dropped headers. Redact sensitive headers in every output unless `--show-secrets` or `--include-secrets` is given. Expire data after 7 days by default.

## Alternatives

- Drop `Authorization` too: safer, but breaks replay for senders that use it.
- Encrypt the database: the key would sit beside the data or require OS keychain integration. Little gain against a same-user attacker.

## Consequences

- Replay works by default for common webhook providers.
- Anyone with access to the user's account can read captured data. This is documented.
