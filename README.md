# Notifications

An optional module for [Modularnost Panel](https://github.com/modularnost/panel).
The module queues matching events in SQLite. Delivery is still in development.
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
