# Notifications

An optional module for [Modularnost Panel](https://github.com/modularnost/panel).
The module queues matching events in SQLite and delivers to Telegram, Discord,
SMTP and HTTPS webhooks.
The admin page shows current grants and warns about gaps in event history.
Requires the
[Contract 4 event API](https://github.com/modularnost/panel/blob/main/docs/modules.md#module-events)
introduced after Panel 0.14.0.

- [Architecture](docs/architecture.md)
- [Implementation plan](https://github.com/modularnost/notifications_module/issues/1)

## Install from the catalog

Use Panel 0.16.0 or newer for composed admin pages. In **Modules → Catalog**, select **Notifications**,
review the pinned image and choose a node for the local data volume. Keep
one replica. Installation grants `event:read`. For deploy alerts approve
`service:read` under **Installed**. Configure panel secret encryption before
adding credentials. No published ports or Docker socket are required.

## Recovery

Back up the panel database and encryption key separately. Stop the module
before copying its local volume, including SQLite journal files. The volume
contains queued event payloads, the cursor and delivery history.

Reinstall on the same node using the same module ID, image digest and
installation method. Before creating any new settings, open **Installed →
Retained module data**, select **Restore** and confirm the new service ID.
Review grants and verify the volume mount and delivery history. Check for
interrupted sends before resending. A stale volume backup can replay alerts.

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

## Set up a failed deployment alert

1. Approve both `event:read` and `service:read` in **Modules**.
2. Open **Notifications > Integrations**. Choose a provider and enter the
   connection details and first recipient. Save the connection.
3. Open the saved recipient to send a real test message. Add more recipients
   to the connection as needed.
4. Open **Notifications > Notifications > Rules** and choose the failed
   deployment preset. Enter an ID, check the stack name (default `production`)
   and select recipients. Turn off **Enabled** to save a draft.
5. Open the saved rule for a sample preview without sending. Enable it when
   ready. **History > Individual attempts** shows timestamps, results and
   reasons for the last 1,000 attempts. Resending preserves the attempt log.

Select an item's ID to edit or delete rules, policies and templates.
Remove references before deleting an item. Leave credential fields blank when
editing a connection to keep the saved credentials. Enter the complete
connection details to replace them. Connection credentials are stored in panel
secrets.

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

## Integrations

Create a connection per bot, webhook or SMTP account. Several named recipients
can share a connection.

| Provider | Credentials | Recipient |
| --- | --- | --- |
| Telegram | Bot token | Numeric chat ID or @username, with optional positive topic ID |
| Discord | HTTPS webhook URL on discord.com | Optional numeric thread ID |
| Email (SMTP) | Host, port, username and password | Bare email address |
| Webhook | HTTPS URL and optional headers | No target required |

Telegram uses HTML mode. Discord disables mentions. The signed admin action
`POST /action/test` accepts a saved destination ID and sends one fixed test
message without adding a job or starting cooldown.

### SMTP and webhook connections

Both use public destinations only. Each new connection checks all resolved
addresses and verifies the server certificate against the original hostname.
Private networks, loopback and link-local addresses are blocked. The network
timeout is 10 seconds.

SMTP uses a sender address and optional subject. With STARTTLS enabled, the
server must offer STARTTLS. Otherwise TLS starts immediately, typically on
port 465. Authentication uses PLAIN inside TLS.

Webhook connections accept POST, PUT, PATCH and DELETE. Use a JSON template
such as `{"message":"{{data.status}}"}`. The module sets
`Content-Type: application/json`, ignores redirects and reads at most 64 KiB
of response body. Test delivery sends a fixed JSON object with a `message` field.

Connection secrets are stored as JSON for SMTP and webhooks. For example,
SMTP uses `{"host":"smtp.example.com","port":587,"starttls":true,"username":"alerts","password":"<password>"}`.
Webhook secrets contain the URL and optional headers, for example
`{"url":"https://example.com/notify","headers":{"Authorization":"Bearer <token>","X-Team":"ops"}}`.
The integration forms construct these values for you.
