---
title: meet
version: 1.4
last-updated: 2026-12-09
---

# meet

Branded 8x8 JaaS (Jitsi as a Service) meeting page. A lightweight Go web app
that serves scheduled video meeting rooms with a branded banner, room-scoped
moderator access, a shared meeting timer, and automatic meeting-artefact
archival.

Visitors go to `meet.example.com/workshop-april` and join a room. The moderator
generates a signed JWT URL via the CLI to get admin privileges and can start
recording from the banner. Video recordings are uploaded to Cloudflare Stream;
on kepler452 the operator receives the playback link, chat and transcript by email when 8x8 supplies each artefact.

## Quickstart

```bash
make init          # creates config/localhost.yaml from example
# edit config/localhost.yaml (addr, base_url)
# create secrets/localhost.yaml with 8x8-keys and recording secrets
# see config/localhost.yaml.example for the full secrets structure
make serve         # start the server
make token ROOM=my-room   # generate a moderator URL
```

## Dependencies

- Go 1.24+
- 8x8 JaaS account with API key
- Cloudflare Stream account (for video archival)
- Exodan local mail for hosts with a recording notification recipient, or WebDAV for the legacy delivery route

## CLI

```
meet                        # start the web server (default: serve)
meet serve --config ...     # start with explicit config files
meet token --room <name>    # generate a moderator JWT URL
meet moderator-link --room <name> --email <addr> --send
                            # send a room-scoped moderator magic link
meet --help                 # show usage
meet --version              # print version
```

### meet-helper (remote SSH shim)

```
meet-helper <host> <subcommand> [args...]
# Examples:
meet-helper light-hugger token --room workshop-april
meet-helper light-hugger moderator-link --room workshop-april \
  --email moderator@example.com --send
meet-helper light-hugger create --room demo \
  --from 2026-05-25 --at 19:00 --duration 2h
meet-helper light-hugger list --filter active
meet-helper light-hugger cancel --room demo
```

`meet-helper` ssh's to the named host and runs any `meet` subcommand there,
supplying the canonical deploy-time config cascade automatically.

### Makefile targets

Both commands also build directly from a fresh checkout with
`go build ./cmd/meet ./cmd/meet-helper`. The Go package in `docs/help/`
embeds the canonical text files directly; no help staging step is required.

```
make build          # build meet and meet-helper binaries
make serve          # build and run with local config
make token ROOM=x   # generate a moderator JWT URL for a room
make test           # lint + regression tests
make vulncheck      # scan Go dependencies with installed govulncheck
make install        # symlink meet and meet-helper to ~/.local/bin
make sync           # git add/commit/pull/push
```

## Config

Three-layer config merged left-to-right:

1. `config/defaults.yaml` - universal baseline (committed)
2. `config/<host>.yaml` via `CONFIG_PATH` env var - host-specific overrides
3. `secrets/<host>.yaml` via `SECRETS_PATH` env var - secrets (age-encrypted for deploy)

The app reads `CONFIG_PATH` and `SECRETS_PATH` environment variables automatically.
The `--config` flag is still supported for explicit override. For local dev,
`secrets/localhost.yaml` (unencrypted, gitignored) is acceptable.

### Config fields

| Field | Location | Description |
|-------|----------|-------------|
| `addr` | config | Bind address (default `127.0.0.1:18085`) |
| `base_url` | config | Public URL, used for banner and token URLs |
| `default-moderator-name` | config | Display name for moderator tokens |
| `meeting.default-duration` | config | Default occurrence/window length for `meet create` (compound, e.g. `4h`, `4:30h`) |
| `meeting.default-open-early` | config | Default lead before an occurrence opens (e.g. `15m`) |
| `recording.notification-recipient` | host config | Mailbox for transfer reports, recording links and attachments |
| `recording.webdav.path` | config | WebDAV destination folder for transcripts, chat logs, and recording-link notifications |
| `recording.player-base-url` | config | Public player base used to form recording playback URLs |
| `recording.local-retention-days` | config | Local retention after a successful upload (default `14`) |
| `recording.cloudflare.stream-ttl-days` | config | Cloudflare Stream retention (default `90`) |
| `8x8-keys.app-id` | secrets | 8x8 JaaS application ID |
| `8x8-keys.key-id` | secrets | 8x8 API key ID (used as JWT `kid` header) |
| `8x8-keys.private-key` | secrets | RSA private key PEM for JWT signing |
| `8x8-keys.public-key` | secrets | RSA public key PEM (not used at runtime) |
| `recording.webdav.url` | secrets | Nextcloud WebDAV base URL |
| `recording.webdav.user` | secrets | Nextcloud username |
| `recording.webdav.password` | secrets | Nextcloud app password |
| `recording.webhook-token` | secrets | Bearer token for 8x8 webhook authentication |
| `recording.cloudflare.account-id` | secrets | Cloudflare account identifier |
| `recording.cloudflare.api-token` | secrets | Cloudflare Stream API token |
| `moderator-auth` | secrets | Room-to-moderator email relationships and SMTP credentials |

## Features

### Branded meeting rooms

Each URL path creates a meeting room (`/workshop-april`, `/writing-group`).
The banner displays the domain in Special Elite font with the subdomain
highlighted. Root `/` serves the default room (configurable).

### Meeting schedules

Rooms are registered with `meet create` and are joinable by guests only during
their window; a moderator JWT bypasses the window. Dates (`--from`, `--on`,
`--ends`) are bare calendar dates; the time-of-day comes from `--at HH:MM`,
required for every form except the all-day `--on`. Windows may be one-off (a
`--from` date and `--at` time with `--duration`, or `--on` for a whole day) or
recurring (`--repeat weekly|fortnightly|monthly` on a `--weekday` at `--at`).
Recurring rooms default to a 4-hour window opening 15 minutes early
(configurable via `meeting.default-duration` and `meeting.default-open-early`).
`--at` is interpreted in UTC by default, or in the IANA zone given by `--tz`
(`--tz Europe/Dublin`), in which case occurrences keep their local wall-clock
time across DST. Creating a recurring room previews its next occurrences, and
`meet list --room <name>` lists a room's upcoming occurrences; `meet list` on
its own shows current and future rooms. See `meet create --help` and `meet list
--help` for the full flag set and examples.

### Moderator access

`meet token --room <name>` generates a JWT URL with moderator privileges and
recording enabled. The JWT is passed to the 8x8 JaaS API client-side.

`/<room>/moderator` presents a Login page where a preapproved moderator
requests a room-scoped magic link. The page is available only while the room is
active; outside an active window it returns the same inactive-room 404 a guest
receives, so it cannot be probed to discover which room names exist. The
email-to-room relationships and SMTP credentials live in
`secrets/<host>.yaml.age`, loaded at runtime through `SECRETS_PATH`.

### Recording

Moderators see a Record/Stop button in the banner. Recordings use 8x8's
cloud recording infrastructure. After a meeting ends, 8x8 sends webhook
events to `POST /webhook/recording`. The server automatically:

- Downloads recordings, transcriptions, and chat logs to a local staging directory
- Uploads video recordings to Cloudflare Stream and records their playback URLs in
  `recordings.csv`
- Emails each download and destination outcome on kepler452. A successful video report carries the Stream link. Chat and transcript messages carry the original files.
- Persists work before acknowledging the webhook. Exodan runs `meet retry-transfers` every minute. A failed stage has five retry slots measured from its first attempt at 5 minutes, 1 hour, 3 hours, 12 hours and 22 hours.
- Stops source retries at the earlier of provider expiry and 24 hours after meeting end, using the artefact event time until the end event arrives. A complete staged file remains eligible for delivery.
- On success, moves files to an `uploaded/` directory for the configured local
  retention period
- Keeps pending and uncertain outcomes in private `transfers/jobs/` records under the state directory. Inspect an uncertain remote outcome before resubmission. Legacy files in `download/` need manual recovery on email-enabled hosts. Hosts without a recipient still use the WebDAV route and its startup recovery.
- Names files as `{room}_{date}_{time}_{duration}.mp4` (recordings),
  `{room}_{date}_{time}_transcript.{ext}` (transcriptions),
  `{room}_{date}_{time}_chat.{ext}` (chat logs)
- Deduplicates webhook deliveries via idempotency keys
- Logs all webhook events for observability

**Prerequisite:** Register `https://<domain>/webhook/recording` in the 8x8
JaaS admin console with the desired event types and the bearer token from
secrets.

### Tile view

All participants are set to tile view on join. Participants can manually
switch back to speaker view if preferred.

### Shared meeting timer

Each room has a server-authoritative timer shown in the meeting banner.
Moderators can configure and control it; participants receive the same state
through server-sent events. The server emits time-based audio cues once per run
and sends a heartbeat every ten seconds to re-anchor clients. Timer settings
persist across restarts, while an active run does not.

Timer sounds play at full application volume:

| Event | Sound |
|-------|-------|
| Start or resume | `start.mp3` |
| Pause | Silent |
| Early warning | `warning.mp3` |
| Timer end | `end-timer.mp3` |
| Grace expiry | `over-time.mp3` |

An unmuted microphone is muted before playback and restored as soon as the
sound ends, without fixed padding. Already-muted microphones stay muted.
Overlapping sounds retain the mute until the last sound ends; intervening
microphone state changes cancel automatic restoration. Playback failure also
releases the cue's mute. Browser and system volume controls still apply.

## Important files

| Path | Purpose |
|------|---------|
| `cmd/meet/main.go` | Entrypoint: serve and token subcommands |
| `cmd/meet-helper/main.go` | SSH wrapper for invoking any meet subcommand on a remote host |
| `internal/server/server.go` | HTTP server, routing, domain parsing |
| `internal/server/webhook.go` | Webhook handler, download/upload pipeline |
| `internal/server/timer.go` | Shared per-room timer state and server-fired cues |
| `internal/server/static/index.html` | Meeting page template (embedded) |
| `internal/server/static/SpecialElite-Regular.woff2` | Banner font (embedded) |
| `config/defaults.yaml` | Default config |
| `config/<host>.yaml` | Per-host config overrides (see `config/example-host.yaml.example`) |
| `secrets/<host>.yaml.age` | Per-host secrets (see `secrets/example-host.yaml.example`) |
| `docs/8x8-embed.md` | 8x8 JaaS embed API reference |

## Deployment

Deployed via `deploy-app` from the hetzner deploy toolchain. The Makefile
contains local dev targets only - no deploy, SSH, or systemd targets.

## Changelog

- **1.4, 2026-12-09**. Documented recording transfer notifications and scheduled recovery.

- 2026-11-23: Embed canonical CLI help directly for builds from published tags;
  expose the Go dependency scan as `make vulncheck`.

- **1.2, 2026-10-03:** Replaced timer sounds, made pause silent, restored full
  application volume and tied microphone restoration to playback completion.

## Licence

MIT - Copyright Tadhg O'Brien
