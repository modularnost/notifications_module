# Notifications

An optional module for [Modularnost Panel](https://github.com/modularnost/panel).
The module queues matching events in SQLite and delivers to Telegram and Discord.
The admin page shows current grants and warns about gaps in event history.
Requires the
[Contract 4 event API](https://github.com/modularnost/panel/blob/main/docs/modules.md#module-events)
introduced after Panel 0.14.0.

- [Architecture](docs/architecture.md)
- [Implementation plan](https://github.com/modularnost/notifications_module/issues/1)

## Run from source

Build on the node that will keep the local `/data` volume.

```sh
docker build -t notifications:dev .
```

Deploy from a Swarm manager. Set `PANEL_NETWORK` and `PANEL_CORE_URL` if
the overlay network or the panel's internal address differs.

```sh
export NOTIFICATIONS_NODE=your-data-node-hostname
export PANEL_NETWORK=panelnet
export PANEL_CORE_URL=http://panel:8080
docker stack deploy --resolve-image never -c stack.yml notifications
```

In **Modules**, approve `event:read` and open **Notifications** as an admin.
Optional `service:read` covers deployment events. Keep one replica on the
same node. The service runs as UID 10001 without a Docker socket.

On first access the module skips existing history through the first page
with fewer than 64 events. Events arriving during this initial scan can also
be skipped. Restarts resume from the cursor in `/data/notifications.db`.
If the cursor expires, the module records a persistent warning and processes
all remaining history. Removing the volume resets the cursor and loses queued jobs.

## Delivery

Four workers process independent recipients. Jobs for the same rule and
destination run in event order. Each attempt uses current grants and settings.
Until an adapter is available, its jobs wait in the queue.

The retry count excludes the first attempt. Temporary errors and timeouts
back off from 1 second to 256 seconds, respecting longer provider delays.
Permanent failures stop immediately. A successful send starts the configured
cooldown for that rule and destination.

A timeout can mean the recipient already received the message. Retries and
manual resends can therefore duplicate it. After a restart, interrupted sends
are marked failed with an unknown outcome. Preparation resumes automatically.

The admin page shows up to ten results or scheduled retries, without event
bodies or provider responses. SQLite retains the last 1,000 completed jobs,
including their original events for resend. Protect the data volume accordingly.
Resend requeues the selected job with a fresh attempt count and bypasses
cooldown. It still checks the current rule and permissions.

## Chat channels

Create one channel per bot or webhook. Store credentials in panel secrets.
Several destinations can reference the same channel.

| Kind | Secret | Destination |
| --- | --- | --- |
| `telegram` | Bot token | `target` is a numeric chat ID or `@username`. Optional `topic` is a positive integer. |
| `discord` | HTTPS webhook URL on `discord.com` | Leave `target` empty for the webhook channel or use a numeric thread ID. |

Telegram uses HTML mode. Discord disables mentions. The signed admin action
`POST /action/test` accepts `{"destination":"ops"}` and sends one fixed test
message to that saved destination without adding a job or starting cooldown.
The configuration screens are still in development.
