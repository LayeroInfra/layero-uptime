# Layero Uptime

**An uptime monitor on your own Dockerfile: it checks addresses once a minute, keeps the history in Postgres, shows a status page and messages Telegram when a site goes down and comes back.**
An example app on [Layero](https://layero.ru) with the [Always On](https://docs.layero.ru/en/runtime/always-on) mode.

[Live demo](https://uptime.layero.app) · [Article: how it's built](https://docs.layero.ru/en/runtime/example-uptime) · [Русский](README.md)

![Layero Uptime status page](docs/img/status.png)

## Why Always On

The checks run in the background, without visitors. Without the mode the
platform freezes an app 20 seconds after the last request and puts it to sleep
after 15 minutes — and the checks stop with it. The status page shows it right
away: grey bars on the timeline are minutes without a check.

With the mode the app doesn't sleep: checks run around the clock, and after a
crash or a new deploy the platform starts it again by itself.

## What's inside

| | |
|---|---|
| `main.go` | HTTP server: status page `/` (the platform's start check hits it), JSON `/api/status`, `/health` for external monitors |
| `monitor.go` | The check loop every `CHECK_INTERVAL`, Telegram notifications on state changes |
| `store.go` | Tables `uptime_targets` and `uptime_checks`, the last-hour timeline |
| `Dockerfile` | Built in `golang:1.25-alpine`, run in `distroless`: the image holds only the binary |
| `layero.json` | `{"runtime": "docker"}` — build from the Dockerfile |

The tables are created on start. Only the server has rights to them: if the
Data API is on for the database, the browser doesn't see them.

## Quick start — 5 minutes

You need a Layero account with a Postgres database in the organization (one
shared database is included in the Pro plan) and Node 20+ for the CLI.

```bash
git clone https://github.com/LayeroInfra/layero-uptime && cd layero-uptime
npx layero@latest login

# a database, if you don't have one yet — the connection string arrives in LAYERO_DATABASE_URL
npx layero@latest db create uptime

# first deploy: project, address and database connection
npx layero@latest deploy --name layero-uptime --address my-uptime --db uptime

# which addresses to check — and a deploy so the variables apply
npx layero@latest env set "TARGETS=https://example.com,https://example.org"
npx layero@latest deploy

# Always On: the price is confirmed explicitly
npx layero@latest always-on on basic --confirm-price 590
```

The price is for an organization on the Pro plan; without Pro the CLI shows
its own. Without `--confirm-price` the command orders nothing and only shows
the price.

## Settings

| Variable | Default | What it does |
|---|---|---|
| `TARGETS` | — | Comma-separated addresses. Removed ones are deleted on start together with their history. |
| `CHECK_INTERVAL` | `1m` | How often to check: `30s`, `5m`. Not more often than every 10 seconds. |
| `CHECK_TIMEOUT` | `10s` | How long to wait for an answer. |
| `STATUS_TITLE` | "Статус сайтов" | Status page title. |
| `TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID` | — | Notifications: a bot token from [@BotFather](https://t.me/BotFather) and the chat id. |
| `LAYERO_DATABASE_URL` | — | Connection string. Set by the platform when a database is connected to the project. |

A site counts as down if it doesn't answer within `CHECK_TIMEOUT` or answers
5xx. History is kept for 7 days.

## Run locally

```bash
docker build -t layero-uptime .
docker run --rm -p 8080:8080 \
  -e LAYERO_DATABASE_URL=postgres://… \
  -e TARGETS=https://example.com \
  layero-uptime
```

## License

MIT.
