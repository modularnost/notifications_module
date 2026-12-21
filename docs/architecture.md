# Notifications

**Accepted design.** [Implementation plan #1](https://github.com/modularnost/notifications_module/issues/1).

Notifications runs as an optional Swarm service with an admin-only UI 2 page.
It consumes [Contract 4 events](https://github.com/modularnost/panel/blob/main/docs/modules.md#module-events) with `event:read`.
Optional `service:read` enables deployment events. The panel needs no delivery
workers or channel credentials of its own.

## Routing

| Object | Purpose |
| --- | --- |
| Channel | A Telegram, Discord, SMTP or webhook connection with secret references |
| Destination | A chat, topic, address or endpoint on a channel |
| Rule | Match source, type, schema version and payload fields. Select priority, destinations, template and policy |
| Template | Render event fields safely for each channel |
| Policy | Control retries, cooldown, grouping, schedules and fallback |

Evaluate every enabled rule independently. Match on source and type together.
For example, route `core` / `deploy.finished` v1 to the on-call chat when
`data.stack = production` and `data.status = failed`.
Discover types via `GET /internal/events/types`. Accept field paths for unknown
publishers without code changes. Publishers own thresholds and recovery signals.

Rules run in descending priority, preserving configuration order for ties.
Use `all` (default) or `any` with paths like `data.jobs.0.status`. An empty
condition list matches the envelope alone. Only `missing` matches an absent
field. A present null satisfies `exists`. Use `eq`, `ne`, numeric `lt`, `lte`,
`gt`, `gte` or `matches` (Go regular expression, up to 512 bytes).

Preview substitutes scalar event fields once, without sending. For example,
`{{source}} / {{data.status}}` renders text. Webhooks use JSON with placeholders
inside strings, e.g. `{"status":"{{data.status}}"}`. Telegram substitutions
use HTML escaping, Discord escapes Markdown and breaks mentions, SMTP uses
plain text. Missing values and oversized results fail preview. Limits are
4,096 characters for Telegram, 2,000 for Discord and 16 KiB for SMTP bodies
and webhook JSON.

## Delivery and state

Keep configuration in [panel settings](https://github.com/modularnost/panel/blob/main/docs/modules.md#storage-and-lifecycle) and credentials
in panel secrets. One module replica owns a persistent SQLite volume for the
cursor, delivery queue, policy state and bounded, redacted history.

Long-poll events. Commit all matching jobs and the returned cursor together,
including empty pages. Deduplicate by event ID, rule ID and destination ID.
After HTTP 410, report a history gap and resume from retained events.

Deliver asynchronously with bounded retries. A crash after sending can cause
duplicate delivery. Show outcomes and failures to administrators. Never expose
credentials in templates, previews or logs.
