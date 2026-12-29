# 0005: Replay destination policy

Status: accepted (implemented in Milestone 5)

## Context

The brief asks for SSRF protection, including blocking loopback "where appropriate". Loopback is also the main destination. In Porthook the user chooses the URL, so the real risks are DNS tricks, redirects, mistakes, and sending credentials off-machine.

## Decision

Allow loopback. Require confirmation or an allowlisted host for private and public addresses. Always block link-local, metadata, multicast, unspecified and reserved addresses. Check resolved addresses, connect only to a checked address, ignore proxy variables, and never follow redirects. Strip credential headers off-machine unless the user opts in.

## Consequences

- Normal local replay has no prompts, including names like `app.test` that resolve to loopback.
- Reaching a VM, or Windows from WSL2, needs a one-time allowlist entry.
- Scripts must name a new host with `--allow-host`; there is no `--yes`.
- Users who depend on an HTTP proxy cannot replay through it.
