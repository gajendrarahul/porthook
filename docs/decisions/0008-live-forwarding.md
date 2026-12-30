# 0008: Live forwarding

Status: accepted (implemented for 1.1)

## Context

Replaying each webhook by hand is slow while building a handler. Sending captures on automatically must not make capturing less reliable, or give a way around the protections of `replay`. The [design](../designs/live-forwarding.md) has the details.

## Decision

`webhook listen --forward-to <url>` sends each capture through the replay engine, one at a time, after it is saved and its sender is answered.

- The sender gets the listener's own answer, never the app's.
- A URL without a path forwards every path, with a warning.
- Failed forwards are not retried.
- Requests from web pages are captured but not forwarded.

## Alternatives

- Return the app's answer: allows handshakes and provider retries, but ties capturing to the app and lets the listener return data that is not its own.
- Require a path: safer, but less than people already expose with a tunnel to the app, and it rules out apps with several providers.
- Retry: after a lost connection the app may already have handled the request, so its effects could happen twice.
- Mark forwards in the history: needs a schema change that would stop 1.0 from opening the database.

## Consequences

- An app that is slow or stopped never causes a lost capture.
- A provider sees success even if the app fails, so failures are visible only in Porthook.
- Handshakes that need the app's answer do not work through the listener.
