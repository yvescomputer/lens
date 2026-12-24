# Running Lens behind a proxy with Docker Compose

This folder runs Lens as one container that no host port leads to. Only a reverse proxy on the same Docker network can
reach it. For the short version with `docker run`, and for every setting, see [Self-hosting](../docs/site/self-hosting.md).

| File | What |
|---|---|
| `compose.yaml` | the Lens container: read-only, no capabilities, not root, limited to 8 GB of memory and 8 CPUs |
| `Caddyfile` | an example proxy with TLS |
| `lens.env.example` | settings to copy to `/etc/lens/lens.env` |

## First start

Build the image, then make the key and the data directory. The container runs as user 10001 and has no other rights, so
that user must own both.

```sh
docker build -t lens .
sudo install -d -m 700 -o 10001 -g 10001 /var/lib/lens /etc/lens
docker run --rm -v /etc/lens:/keys lens keygen /keys/root.key
```

Store a copy of `/etc/lens/root.key` offline. Without it, neither the server nor a backup can be read again.

Create the network that Lens and the proxy share. A fixed subnet lets Lens tell the proxy from everybody else, which it
needs for rate limits and the audit log.

```sh
docker network create --subnet 172.30.0.0/24 lens_edge
```

Copy the settings, change the origin and the addresses, and start:

```sh
sudo cp deploy/lens.env.example /etc/lens/lens.env
sudo editor /etc/lens/lens.env
docker compose -f deploy/compose.yaml up -d
docker compose -f deploy/compose.yaml exec lens lensd user create --email ada@example.com --name Ada
```

Compose reads `/etc/lens/lens.env` as the user who runs it. If that is not root, put the file somewhere else and set
`LENS_ENV_FILE`.

## Proxy

Any proxy works if it does three things: it ends TLS, it sets `X-Forwarded-For`, and it does not buffer responses, because
live tail is a stream. With Caddy, use the example here:

```sh
docker run -d --name caddy --restart unless-stopped --network lens_edge -p 80:80 -p 443:443 -p 443:443/udp \
  -v "$PWD/deploy/Caddyfile:/etc/caddy/Caddyfile:ro" -v caddy_data:/data caddy:2
```

## Backup and restore

`lensd backup` works while the server runs. It writes one file with the metadata, the events and the write-ahead log,
encrypted for the root key. Send it straight off the machine:

```sh
docker compose -f deploy/compose.yaml exec -T lens lensd backup - > lens-$(date +%F).backup
```

The command ends with an error if anything is missing, so check its exit code. To restore, stop Lens, start from an empty
data directory that user 10001 owns, and use the root key that was in use when the backup was made:

```sh
docker compose -f deploy/compose.yaml run --rm -T lens restore - < lens-2026-01-31.backup
docker compose -f deploy/compose.yaml up -d
```

Try a restore on another machine once, before you need one.

For a backup every night, the newest 14 kept in `/var/backups/lens`:

```sh
sudo install -m 755 deploy/backup/lens-backup /usr/local/bin/
sudo install -m 644 deploy/backup/lens-backup.service deploy/backup/lens-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now lens-backup.timer
```

They are on the same disk as the data. That helps against a mistake and not against a broken disk, so copy them to another
place too. With [object storage](../docs/site/self-hosting.md#object-storage), put `LENS_BACKUP_TO_BUCKET=1` into
`/etc/lens/backup.env` and each backup goes to the bucket as well.

## Update

```sh
git pull
docker build --build-arg VERSION=$(git describe --tags --always) -t lens .
docker compose -f deploy/compose.yaml up -d
```

Lens is down for the few seconds between the containers. The SDKs keep events in memory and send them again. Make a
backup first: Lens upgrades its own files at the start, and an older version may not read them afterwards.

## Change the root key

```sh
docker run --rm -v /etc/lens:/keys lens keygen /keys/new.key
docker compose -f deploy/compose.yaml stop
docker run --rm --env-file /etc/lens/lens.env -v /var/lib/lens:/data -v /etc/lens:/keys lens rotate-key /keys/new.key
sudo mv /etc/lens/new.key /etc/lens/root.key
docker compose -f deploy/compose.yaml up -d
```

This moves the wrapped keys to the new root key and does not touch the logs. Backups from before still need the old key.

## Health

The container is healthy when `lensd healthcheck` succeeds, which asks `/healthz`. That route writes to the database and
the write-ahead log, so it also notices a full or read-only disk. Lens writes its own log to stderr as JSON lines, without
queries, tokens or paths.
