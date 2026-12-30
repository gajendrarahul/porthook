# Live webhook forwarding

Status: approved on 2026-12-30 and implemented. To be released as 1.1.0. The code is authoritative.

## Summary

`porthook webhook listen --forward-to <url>` sends each webhook to your app as soon as it is captured. Today that takes a separate `webhook replay` for every request.

```console
$ porthook webhook listen --forward-to http://localhost:8000/api/webhooks/stripe
Listening on http://127.0.0.1:4780 (press Ctrl+C to stop)
Forwarding to http://localhost:8000/api/webhooks/stripe
14:02:11  k3v9x2m4q7ab  POST /hook  1.2 KiB
14:02:11  k3v9x2m4q7ab  -> 200 OK  38 ms
14:02:15  p8d1n5r6t0cd  POST /hook  1.1 KiB
14:02:15  p8d1n5r6t0cd  -> 500 Internal Server Error  12 ms
^C
Stopped. Captured 2 requests. Forwarded 2: 1 accepted, 1 not accepted.
```

It reuses the replay engine, so the destination rules, header handling, signature labels and history are the same as for `webhook replay`.

## Main decisions

| # | Question | Decision | Cost |
|---|---|---|---|
| D1 | What does the sender receive? | The listener's own answer, once the request is saved. Never the app's answer | A provider sees 200 even if the app fails, so it does not retry. Handshakes that need an answer from the app do not work |
| D2 | May the URL have no path, which forwards every path? | Yes, with a warning | With a tunnel, anyone who has its address can reach every path of the app |
| D3 | Are failed forwards retried? | No. Replay them by hand | A webhook that arrives while the app restarts needs a manual replay |

The reasons are below.

## Goals and non-goals

Goals:

- A capture is never lost, delayed or refused because the app is slow or stopped.
- Forwarding gives no way around a protection that applies to replay.
- Without `--forward-to`, `listen` behaves exactly as it does in 1.0.

Not in this version: returning the app's answer to the sender, automatic retries, several destinations or routes, changing headers or bodies, re-signing, forwarding from the TUI, and a setting that turns forwarding on.

## Command line

| Flag | Meaning |
|---|---|
| `--forward-to <url>` | Send each capture to this URL. Turns forwarding on |
| `--allow-host <host>` | Approve a destination on another machine (repeatable), as for `replay` |
| `--send-credentials` | Send credential headers to another machine too, as for `replay` |

- The last two are usage errors without `--forward-to`.
- `replay.allowed_hosts` and `replay.timeout` apply. `replay.default_destination` does not turn forwarding on: sending must be asked for each time.
- The URL works as it does for `replay --to`. With a path, everything goes to that one path. Without a path, each request keeps its captured path, and Porthook prints: `Warning: the URL has no path, so every path of this app can be reached through the listener.`

### At start

After binding its port and before accepting requests, Porthook checks the destination once. It exits with the same errors and exit codes as `replay` if the URL is invalid (2), blocked (5) or not approved (5).

- On a terminal, a destination on another machine is confirmed once, for this run. Without a terminal, or with `--json`, it needs `--allow-host` or the setting.
- A destination that is the listener itself is refused, because it would forward to itself forever.
- The app does not have to be running yet.

## Behaviour

```text
sender -> listener -> save -> answer sender
                               |
                               +-> queue of IDs -> one worker -> replay engine -> app
                                                                      |
                                                                      +-> history, terminal
```

**Answer first (D1).** The request is saved and answered as it is today, and forwarded afterwards. The alternative is to wait for the app and return its answer. That would tie each capture to the health of the app, and the listener would start returning data that did not come from Porthook, which `docs/SECURITY.md` rules out today (T10). It could be added later as a separate, explicit flag.

**One at a time.** One worker sends requests roughly in the order they were captured; requests that arrive together may swap. This keeps the output readable and suits development servers that handle one request at a time. A slow app delays later forwards, but never captures.

**Bounded queue.** The queue is in memory and holds up to 1,000 IDs. The worker loads each request from the database when its turn comes, so waiting requests use little memory. If the queue is full, the request is captured but not forwarded, and Porthook says so.

**No retries (D3).** After a timeout or a lost connection, the app may already have processed the request, and sending it again could repeat its effects. Each failure is one line in the output, and `porthook webhook replay <id> --to <url>` sends it again.

**Signatures.** Requests are forwarded with the original signature, normally well within Stripe's five minutes. If a request waited too long, its line says that the signature has expired.

**Address checks.** Every forward looks up and checks the destination again, because containers and virtual machines change address. If a local name starts to point at another machine, forwarding to it stops until that host is approved.

**Stopping.** On Ctrl+C the listener finishes current requests, as today. During the same 10 seconds, the worker may finish the forward it is sending; after that it is cancelled and recorded as interrupted. Requests still in the queue are not sent, and the last line counts them. They stay in the database. A new `listen` does not send them, because a restart should not cause surprising old requests.

## Security

Replay always starts with a person choosing one request. Forwarding removes that step: whoever can reach the listener can now cause a request to the app. That changes T10, which relies on captures being inert data, and adds a new threat.

| # | Scenario | Control |
|---|---|---|
| T10 (changed) | A web page posts to the localhost listener, and the request is forwarded | A request with an `Origin` or `Sec-Fetch-Site` header came from a browser. It is captured but not forwarded |
| T16 (new) | Someone who knows the tunnel address reaches the app, which sees a request from its own machine | Forwarding is off by default and chosen per run. A URL with a path limits it to that path. A URL without one prints a warning |

- T5-T8 (internal services, DNS changes, redirects, credentials) are covered because every request goes through the same `Prepare` and `Send`.
- T9 (flooding): the queue limit and the single worker also limit how fast the app can be hit.
- T4 and T12: destination URLs and responses use the same cleaning and redaction as `replay`.
- If the user configures `drop_headers` to drop one of the two browser headers, its name is still recorded, so the check still works.

**Why a URL without a path is allowed (D2).** Pointing a tunnel straight at the app exposes the same paths, so this is no worse than what people do without Porthook. Apps that handle several providers need it. The warning recommends a path.

What remains:

- The app must still verify signatures. Porthook does not check them before forwarding.
- A page that uses DNS rebinding can send a `GET` without either browser header.
- Porthook detects a destination that is the listener itself. It cannot detect a longer loop, such as an approved tunnel address that leads back to the listener.

## Output

Text output adds one line per forward, starting with the time and ID. The capture line keeps its 1.0 format.

With `--json`, each line is one object, as today. Two kinds are added, only when `--forward-to` is used:

| `kind` | `data` |
|---|---|
| `webhook.forwarded` | The same fields as `webhook.replay`. `status` is `null` and `error` is set if there was no response |
| `webhook.forward_skipped` | `request_id`, `reason`, `message` |

`reason` is one of:

| Reason | Meaning |
|---|---|
| `from_browser` | The request came from a web page |
| `queue_full` | Too many requests were waiting |
| `not_stored` | The capture was deleted before its turn |
| `destination` | The address lookup failed, or the destination is now blocked or not approved |

Warnings that would repeat for every request, such as withheld credentials, are printed once per run. With `--json` they are in the `warnings` of each line, as for `replay`. `listen` still exits with 0 after Ctrl+C, even if some forwards failed, because its main job is capturing.

## Implementation

A new package, `internal/webhook/forward`, holds the queue and the worker:

```go
type Store interface {
    Get(ctx context.Context, id string) (webhook.Request, error)
    RecordAttempt(ctx context.Context, a webhook.Attempt) error
}

// Add queues a capture without blocking, or returns ErrQueueFull.
func (f *Forwarder) Add(id string) error

// Run sends queued requests until ctx is cancelled.
func (f *Forwarder) Run(ctx context.Context)

// Waiting returns how many requests were left.
func (f *Forwarder) Waiting() int
```

- `replay` gains a method that checks a destination without a request, for the check at start. `Prepare` uses the same code.
- `cli` calls `Add` from `OnCapture` right after printing the capture, so its result always comes below it. A paused terminal therefore also pauses forwarding.
- Printing captures and results shares the existing lock, so lines do not mix.
- The worker uses the listener's open database. Each forward adds two short operations to the single connection.
- **No database change.** A forward is stored as an ordinary attempt, so `webhook history` shows it. The history does not say whether an attempt was automatic. Recording that needs a schema change, and 1.0 refuses a database from a newer version, so going back to 1.0 would stop working. That is too high a price for a label.
- No new dependency.

## Tests

| Behaviour | Test |
|---|---|
| Method, body and headers arrive as captured | Compare bytes at an `httptest` app |
| A stopped or hanging app does not delay the sender | App that never answers; measure the listener's answer |
| Order, and one request at a time | App that records overlaps |
| Full queue, deleted capture | Small queue; delete before sending |
| Browser requests are saved but not sent | `Origin`, `Sec-Fetch-Site`, and each of them dropped by `drop_headers` |
| Destination rules hold for each request | Fake resolver whose answer changes after the start |
| Credentials stay on this machine; redirects are not followed | As the replay tests, through the forwarder |
| Forwarding to itself is refused | Same port through `127.0.0.1`, `localhost` and an unspecified listen address |
| Ctrl+C | Finishes or interrupts the current forward, and counts the rest |
| 1.0 output is unchanged without the flag | Existing golden files |

`.github/smoke.sh` also gets one forward, so that it runs on every platform.

## Build order

1. The destination check in `replay`, and the `forward` package with its tests.
2. The flags, output and shutdown in `listen`.
3. `docs/SECURITY.md` (T10, T16), the CLI reference, README, and a decision record, `0008`, for D1-D3.

Done when the tests above pass on Linux, macOS and Windows, and the documentation matches.

## Possible later steps

Returning the app's answer with an explicit flag, resending every failed forward with one command, routes to several apps, and re-signing while forwarding.
