# 0004: Process termination

Status: accepted (implemented in Milestone 3)

## Context

A PID shown to the user may belong to another process by the time they confirm. A stop may also be ignored, or undone by a service manager.

## Decision

Identify a process by PID and start time. Open an OS handle, verify identity and port ownership, then signal through that handle. Never escalate from graceful to force automatically. Refuse protected processes and ambiguous targets. For containers, use Docker's own stop, which kills after the timeout, and tell the user. Re-scan afterwards.

## Consequences

- On Linux with pidfd support there is no PID-reuse race. macOS and old kernels keep a small, documented one.
- Windows has no general graceful stop for another process, so it will say so instead of silently forcing.
- Users occasionally need a second command. That is intentional.
