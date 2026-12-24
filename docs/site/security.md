---
title: Security
description: How logs are encrypted, what post-quantum means here, and what Lens does not protect against.
order: 610
section: Operate
---
This page describes what Lens does and where the protection ends.

## In transit

Connections use TLS 1.3 with the hybrid key exchange X25519MLKEM768 when the client supports it, which current browsers, Go and OpenSSL 3.5 do. Older clients fall back to X25519. OTLP, the SDKs, the CLI and MCP all use the same HTTPS address.

## At rest

- Log files are Parquet, encrypted with AES-256-GCM. Each organisation has its own random 256-bit key.
- The write-ahead log, where events go first, is encrypted with AES-256-GCM too.
- Organisation keys are stored wrapped with HPKE, using a hybrid of X25519 and ML-KEM-768. The private key for that is derived from a 32-byte root key, which lives in a file outside the data directory.
- Deleting an organisation destroys its key. Old copies of its log files can then no longer be decrypted, unless someone kept the root key together with an old copy of the metadata database.

A stolen disk image or backup of the data directory without the root key file does not reveal logs.

Account data sits in a SQLite database next to the logs. Two-factor secrets, webhook addresses and queued mails are encrypted in it. Passwords and tokens are only there as hashes. The rest is not encrypted by Lens: email addresses, names, dataset names, saved queries and monitor queries. Do not put secrets into those.

## What post-quantum means here

A large quantum computer could break the classical key exchange that most of the web used until recently. Someone could record encrypted traffic today and decrypt it then. Lens uses hybrid key exchange in transit and hybrid key wrapping at rest, so an attacker would have to break both X25519 and ML-KEM-768. AES-256 is considered safe against known quantum attacks.

What it does not mean:

- **Certificates are classical.** No public certificate authority issues post-quantum certificates yet. A quantum computer that exists at the moment of the connection could impersonate the server. Recorded traffic stays safe.
- **It depends on your client.** If your client or a proxy in between does not offer X25519MLKEM768, that connection is classical. You can check with OpenSSL 3.5 or newer:

```sh
openssl s_client -connect lens.yves.computer:443 -groups X25519MLKEM768 </dev/null 2>&1 | grep -i "group"
```

## What Lens can see

Lens is **not** end-to-end encrypted. The server has to read your logs to search them, and holds the keys in memory while it runs. Whoever controls the running server, or has both the root key and the data, can read all logs on it. If you cannot accept that, [run your own](/docs/self-hosting).

Do not log passwords, card numbers or access tokens. The SDKs redact values under suspicious keys such as `password`, `authorization` and `api_key` by default, but they do not look inside message text.

## Accounts

- Passwords have at least 12 characters, common ones are refused, and they are hashed with Argon2id (64 MB, 3 passes) after an HMAC with a server key.
- Two-factor sign-in uses time-based codes (TOTP), with 10 single-use recovery codes. A password reset does not turn it off.
- Sessions end after 30 days without use and after 90 days at the latest. You can see and end them under **Settings, Security**.
- Failed sign-ins slow down with every attempt. The wait has an upper limit, so nobody can lock you out for good.
- You get a mail for a sign-in from a new device, a changed password, changed two-factor settings and a new token.

## Tokens and agents

Tokens are 256-bit random values, shown once and stored as SHA-256. They carry scopes, can be limited to datasets and can expire, and they never allow more than the person who created them may do.

MCP clients sign in with OAuth 2.1: PKCE is required, redirect addresses must match exactly (only the port may differ for programs on your own machine), the consent page shows the client's name and where it sends you, and a refresh token that is used twice ends the whole grant.

Log text can contain instructions aimed at an AI agent. Read [Log content is untrusted](/docs/agents) before you give an agent more than the `query` scope.

## Organisations

Data of different organisations is separated in the file layout, by encryption key and in every query. A query can read one dataset, and only if the caller may see it. LQL never becomes SQL text with user input in it: values are bound as parameters, and the database engine has no access to files or the network beyond the log files.

Settings changes, sign-ins, tokens and deletions are written to an audit log that owners and admins can read. It keeps one year, and at most the newest 100,000 entries.

## Limits of this setup

- Lens runs on one machine. There is no replication. Backups are the operator's job. Older logs can live in [object storage](/docs/self-hosting#object-storage), encrypted before they leave the server.
- There has been no external security audit.
- There is no SOC 2 or ISO 27001 certificate.

## Reporting a problem

Report vulnerabilities privately through [GitHub security advisories](https://github.com/yvescomputer/lens/security/advisories/new), not in a public issue.
