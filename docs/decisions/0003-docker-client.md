# 0003: Docker client

Status: accepted (implemented in Milestone 3)

## Context

Porthook needs three Engine API calls: ping, list containers, stop a container.

The official client, `github.com/moby/moby/client`, is at v0.6.4, so its Go API may still change. A minimal program using it was 7.8 MB with 18 linked modules, including OpenTelemetry. The same check using `net/http` over the Unix socket was 5.9 MB with none.

## Decision

Write a small client in `internal/docker` using `net/http`. Read the daemon's API version from `/_ping` and use a version both sides support. Support `DOCKER_HOST`, then the current Docker context, then the default socket, for local endpoints only.

## Consequences

- No Docker dependency on Linux or macOS. Windows named pipes will probably need `github.com/Microsoft/go-winio` in Milestone 6.
- We own version negotiation, context lookup and error mapping, tested against a fake API.
- If the future Docker module needs many more endpoints, revisit this. `ports.ContainerSource` hides the choice.
