---
title: Vision
version: 0.3
last-updated: 2026-12-09
---

# Vision

meet is a self-hosted, branded wrapper around 8x8 JaaS (Jitsi as a Service)
for small-scale video meetings. The goal is a simple, scriptable meeting
tool with full control over branding, authentication, and data retention.

## Goals

- **Minimal surface area.** A single Go binary serves scheduled meeting rooms,
  handles webhooks, manages room and timer state, and generates moderator
  tokens. It keeps room history and durable transfer state in local files.
- **Own your data.** Recordings, transcriptions, and chat logs are
  automatically downloaded before the 8x8 link expires. Video is retained in
  Cloudflare Stream. On kepler452 the operator receives the playback link, transcript and chat through Exodan mail, with an outcome for each transfer attempt. Hosts without a notification recipient retain their configured WebDAV route.
- **CLI-first administration.** Moderator access is generated via CLI
  (`meet token`) or delivered to a preapproved room moderator through a
  room-scoped magic link. There is no web administration panel.
- **Scriptable and composable.** Room names are URL paths. Token generation
  and room scheduling are CLI operations. The webhook and timer interfaces use
  standard HTTP. Everything integrates with shell scripts and automation.

## Non-goals

- Multi-tenant or multi-user admin (single operator assumed)
- Custom video infrastructure (delegates to 8x8 JaaS)
- Mobile apps (the web UI is responsive via JaaS)
- General user accounts or a multi-user administration system

## Changelog

- **0.3, 2026-12-09**. Added transfer outcome mail and attachment delivery.

- **0.2, 2026-10-02:** Reconciled the vision with scheduled rooms,
  room-scoped moderator access, the shared timer, and Cloudflare Stream video
  archival.
