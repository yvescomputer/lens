---
title: Self-hosting
description: Run Lens on your own machine. One container, one data directory, one key file.
order: 600
section: Operate
---
Lens is one process with an embedded database. It needs one data directory and one key file, and no other services. A machine with 2 cores and 4 GB of memory is enough to start.

Running Lens yourself is free for personal projects. A company needs a licence, which is part of the Ultra plan, or write to legal@yves.computer. Nobody may offer Lens to others as a hosted service. See [the licence](https://github.com/yvescomputer/lens/blob/main/LICENSE).

## Start

You need Docker and a domain name that points at the machine.

```sh
git clone https://github.com/yvescomputer/lens
cd lens
docker build -t lens .
```

Create the root key and the data directory. The container runs as user 10001.

```sh
sudo mkdir -p /etc/lens /var/lib/lens
sudo chown 10001 /etc/lens /var/lib/lens
docker run --rm -v /etc/lens:/keys lens keygen /keys/root.key
```

Write the settings to `/etc/lens/lens.env`:

```sh
LENS_ORIGIN=https://lens.example.com
LENS_DATA=/data
LENS_ROOT_KEY_FILE=/keys/root.key
LENS_LISTEN=0.0.0.0:8080
LENS_SIGNUPS=closed
LENS_UNLIMITED_EMAILS=you@example.com
```

Start it, reachable only from the machine itself:

```sh
docker run -d --name lens --restart unless-stopped \
  --env-file /etc/lens/lens.env \
  -v /var/lib/lens:/data -v /etc/lens:/keys:ro \
  -p 127.0.0.1:8080:8080 \
  --cap-drop ALL --security-opt no-new-privileges --read-only --tmpfs /tmp \
  lens
```

Create your account. The command asks for a password, and no mail is needed:

```sh
docker exec -it lens lensd user create --email you@example.com --name "Your Name"
```

Then put a reverse proxy with TLS in front. For Caddy, this is the whole configuration:

```text
lens.example.com {
	reverse_proxy 127.0.0.1:8080 {
		flush_interval -1
	}
}
```

Caddy gets a certificate by itself and offers the post-quantum key exchange. Set `LENS_TRUSTED_PROXIES` to the address Lens sees the proxy under, so that rate limits and the audit log use the real client address.

The folder `deploy/` in the repository has a compose file and notes for running it that way.

## Keep the root key safe

**Without the root key file your logs cannot be read again.** Lens has no copy. Store one offline, for example in a password manager, and never next to a backup of the data directory. Lens refuses to start if the key file lies inside `LENS_DATA` or can be read by other users.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `LENS_ORIGIN` | `http://localhost:8080` | public address, exactly as in the browser |
| `LENS_DATA` | `data` | data directory |
| `LENS_ROOT_KEY_FILE` | none, required | root key, outside the data directory |
| `LENS_LISTEN` | `127.0.0.1:8080` | address to listen on |
| `LENS_TLS_CERT`, `LENS_TLS_KEY` | none | serve TLS without a proxy |
| `LENS_TRUSTED_PROXIES` | none | addresses or ranges whose `X-Forwarded-For` is believed |
| `LENS_SIGNUPS` | `open` | `open`, `invite` or `closed` |
| `LENS_UNLIMITED_EMAILS` | none | organisations owned by these users have no quota |
| `LENS_FREE_INGEST_GB` | 5 | per organisation and month, 0 for no limit |
| `LENS_FREE_RETENTION_DAYS` | 30 | longest retention |
| `LENS_FREE_DATASETS` | 20 | datasets per organisation |
| `LENS_MAX_DISK_GB` | 60 | above this, ingest answers 507. 0 for no limit |
| `LENS_S3_ENDPOINT`, `LENS_S3_BUCKET`, `LENS_S3_REGION`, `LENS_S3_ACCESS_KEY`, `LENS_S3_SECRET_KEY` | none | [object storage](#object-storage) for older logs |
| `LENS_LOCAL_GB` | 20 | with object storage: how much of the logs stays on the server, at most half of `LENS_MAX_DISK_GB` |
| `LENS_QUERY_MEMORY_MB` | 2048 | memory for queries. For moments the server can take twice as much in total |
| `LENS_QUERY_THREADS` | half of the cores | threads for queries |
| `LENS_MAIL_MODE` | `log` | `ses` sends mail, `log` prints it to the log |
| `LENS_MAIL_FROM` | none | sender, like `Lens <lens@example.com>` |
| `LENS_SES_CONFIGURATION_SET` | none | optional |
| `LENS_STRIPE_KEY`, `LENS_STRIPE_WEBHOOK_SECRET` | none | sell the paid plans of the hosted Lens. [The licence](https://github.com/yvescomputer/lens/blob/main/LICENSE) allows this only to its owner |
| `AWS_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | none | for Amazon SES |

With `LENS_MAIL_MODE=log`, sign-up codes and alerts appear only in the server's log. That is fine for one person, and wrong for a server that others use: anyone who can read that log can read the codes.

## Object storage

Without it, all logs stay on the server's disk. With it, the server keeps new logs and the ones you used last, and everything older lives in a bucket. The bucket can grow without limit and costs a few dollars per terabyte and month.

It works with every storage that speaks the S3 protocol, for example Backblaze B2, Cloudflare R2, Hetzner, OVHcloud, AWS or MinIO. Make a private bucket and a key that can read, write and delete in this bucket only, then set:

```sh
LENS_S3_ENDPOINT=https://s3.eu-central-003.backblazeb2.com
LENS_S3_BUCKET=my-lens-logs
LENS_S3_REGION=eu-central-003
LENS_S3_ACCESS_KEY=...
LENS_S3_SECRET_KEY=...
```

`docker exec lens lensd check-bucket` tries the settings. If the bucket keeps old versions, as on Backblaze B2, set its lifecycle rule to keep only the last version. Otherwise deleted logs may stay there.

- A day of logs moves a few hours after it ends in UTC, or earlier when the server runs out of its `LENS_LOCAL_GB`.
- Files are encrypted before they leave. The storage provider cannot read them.
- The first search over old logs takes longer, because the files come back first.
- While the storage is down, new logs still work and old ones wait on the server's disk.
- Two servers must not share a bucket.

Do not remove the settings later: the server does not start without the storage its logs are in.

## Backup

```sh
docker exec lens lensd backup - > lens.backup
```

This writes a consistent copy of the metadata and all events while the server runs, encrypted for the root key. Check the exit code: the command fails if anything is missing. To restore, use an empty data directory and the root key that was in use when the backup was made:

```sh
docker run --rm -i -v /var/lib/lens:/data -v /etc/lens:/keys:ro lens restore - < lens.backup
```

With [object storage](#object-storage), `docker exec lens lensd backup --to-bucket` writes the backup to the bucket, under `backups/`, and replaces it after 14 days. Logs that are in the bucket already are not in the backup. A restored server reads them from there, so restore a backup within 14 days and keep the bucket.

## Change the root key

```sh
docker run --rm -v /etc/lens:/keys lens keygen /keys/new.key
docker stop lens
docker run --rm --env-file /etc/lens/lens.env -v /var/lib/lens:/data -v /etc/lens:/keys:ro lens rotate-key /keys/new.key
sudo mv /etc/lens/new.key /etc/lens/root.key
docker start lens
```

This moves the wrapped keys to the new root key and does not touch the logs. Keep a copy of the old key for as long as you keep backups made with it. Rotation helps when a key file has leaked. It does not help if someone already had both the old key and a copy of the data.

## Update

```sh
git pull
docker build -t lens .
docker rm -f lens
```

Then run the start command again. Lens upgrades its own files at start. Make a backup first, because an older version may not read them afterwards.

## Health

`GET /healthz` answers 200 when Lens can write to disk. Lens writes its own log as JSON to stderr, without queries or tokens in it. You can send it to Lens itself with [Vector](/docs/vector).

## Use it from tools

Every page of these docs on your server shows your own address. For the CLI, log in with your address once, and it is remembered:

```sh
lens login --url https://lens.example.com
```

SDKs read `LENS_URL`.
