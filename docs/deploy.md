# Running kilerstack on a server

This is how one production server runs kilerstack today. Adapt names and paths to your setup.

## Layout

| Thing | Where |
|---|---|
| Binary | `/usr/local/bin/kilerstack` |
| Settings | `/etc/kilerstack/env` (0600) |
| Data, secrets, backups, storage | `/var/lib/kilerstack` (0700). `.admin_password` and `.db_password` live here. |
| Service | `kilerstack.service` (systemd, `Restart=always`) |
| TLS proxy | Caddy 2 |

`/etc/kilerstack/env` example:

```sh
KILERSTACK_INSTANCE=prod
KILERSTACK_PORT_RANGE=8000-8999
KILERSTACK_DATA_DIR=/var/lib/kilerstack
KILERSTACK_LISTEN=127.0.0.1:8000
KILERSTACK_BASE_DOMAIN=base.example.com
KILERSTACK_PUBLIC_URL=https://base.example.com
KILERSTACK_URL_SCHEME=https
```

Ports: gateway `8000`, Postgres `8001`, Realtime `8004`, two ports per project from `8010`. All bind `127.0.0.1`.
kilerstack also listens on the Docker bridge so Edge Functions can call it.

## Addresses and DNS

- Panel: `https://base.example.com`. Project: `https://<ref>.base.example.com`.
- DNS: `base` and `*.base` A records to the server. If you use Cloudflare, keep them DNS-only: the free plan's
  certificate does not cover a second-level wildcard.

## TLS (Caddy on-demand)

```caddyfile
{
	on_demand_tls {
		ask http://127.0.0.1:8000/api/internal/tls-ask
	}
}
https:// {
	tls {
		on_demand
	}
	reverse_proxy 127.0.0.1:8000
}
```

Caddy asks `/api/internal/tls-ask?domain=<name>` before it issues a certificate. kilerstack answers 200 only for the panel
host and existing projects. A request that came through Caddy (it carries `X-Forwarded-For`) gets 404 there.

## Firewall

Default deny incoming. Allow `22`, `80`, `443`, and `172.16.0.0/12` to port `8000` (Docker networks to the gateway).
Without the last rule every Edge Function call to its own project hangs until it times out.
After any firewall change, test one function call, not only the public ports.

## With Docker Compose

`compose.yaml` runs the same setup in containers: the server, and with `--profile tls` Caddy. One command starts everything.

```sh
cp .env.example .env      # set KILERSTACK_DATA_DIR (absolute host path)
docker compose up -d
```

- The server container uses the host network and the host Docker socket. It starts Postgres and the project containers as siblings.
- The data directory is mounted at the same path inside and outside the container. The sibling containers bind-mount that path from the host.
- The first `up` builds the builtin functions image (`images/functions`), because `ghcr.io/kilerstack/functions` is private.
- `scripts/compose-test.sh` checks the whole path: up, project, sign-up, REST, a function, restart, clean-up.
- The socket gives root on the host. Read the limits in the how-to page.

Steps, HTTPS, backup and upgrade: [Run everything with Docker Compose](https://kilerstack.github.io/how-to/docker-compose).

## Rate limits

Anon key only (`service_role` is exempt). Over a limit: 429 with `Retry-After`.

Per client IP and project, per minute: 30 to `/auth/v1/token`, 30 to OTP and MFA verify, 10 to each of
signup, recover, otp, magiclink and resend.

Per account (a hash of the e-mail address or phone number, any IP), so a slow attack from many addresses is stopped too:
10 password sign-ins per 5 minutes, 10 code checks (`/auth/v1/verify`) per 10 minutes, 5 mails (recover, otp, magiclink, resend)
per 10 minutes. The counters live in memory: a restart resets them.

Panel login locks after 5 failures for 15 minutes.

## Update

```sh
cp .deploy.env.example .deploy.env   # set the ssh target and key
scripts/deploy.sh                    # build linux/arm64, copy, restart
```

Restarting kilerstack does not stop project containers. Only the gateway is down for a few seconds.

## Backups

Nightly `pg_dump` per project into `<data>/backups`, on the same disk. Set an S3-compatible bucket (R2, S3, MinIO) and kilerstack
copies every backup there: see "Off-server copies" in [CLI and operations](./operations). One disk failure otherwise loses everything.

## Checklist after each deploy

- `curl -sI https://<panel host>/login` shows `Strict-Transport-Security`.
- One Edge Function call works.
- If a project uses SMTP, send one real mail.
