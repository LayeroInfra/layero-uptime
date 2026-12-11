# Layero Uptime

**Монитор сайтов на своём Dockerfile: раз в минуту проверяет адреса, хранит историю в Postgres, показывает страницу статуса и пишет в Telegram, когда сайт падает и поднимается.**
Пример приложения на [Layero](https://layero.ru) с режимом [«Всегда включено»](https://docs.layero.ru/runtime/always-on).

[Живое демо](https://uptime.layero.app) · [Статья: как это собрано](https://docs.layero.ru/runtime/example-uptime) · [English](README.en.md)

![Страница статуса Layero Uptime](docs/img/status.png)

## Зачем здесь «Всегда включено»

Проверки идут в фоне, без посетителей. Без режима платформа замораживает
приложение через 20 секунд без запросов и усыпляет через 15 минут — и
проверки встают вместе с ним. На странице статуса это видно сразу: серые
столбики на шкале — минуты, когда проверки не было.

С режимом приложение не засыпает: проверки идут круглые сутки, а после
падения или нового деплоя платформа поднимает его сама.

## Что внутри

| | |
|---|---|
| `main.go` | HTTP-сервер: страница статуса `/` (по ней платформа проверяет запуск), JSON `/api/status`, `/health` для внешних мониторов |
| `monitor.go` | Цикл проверок раз в `CHECK_INTERVAL`, уведомления в Telegram при смене состояния |
| `store.go` | Таблицы `uptime_targets` и `uptime_checks`, шкала за последний час |
| `Dockerfile` | Сборка в `golang:1.25-alpine`, запуск в `distroless`: в образе только бинарник |
| `layero.json` | `{"runtime": "docker"}` — собирать по Dockerfile |

Таблицы создаются сами при запуске. Права на них есть только у сервера: если к
базе включён Data API, браузер их не видит.

## Быстрый старт — 5 минут

Нужны: аккаунт Layero и база Postgres в организации (одна общая база входит в
тариф Pro), Node 20+ для CLI.

```bash
git clone https://github.com/LayeroInfra/layero-uptime && cd layero-uptime
npx layero@latest login

# база: создайте, если её ещё нет, — строка подключения придёт в LAYERO_DATABASE_URL
npx layero@latest db create uptime   # не первая база — платная, CLI попросит --confirm-price

# первый деплой: проект, адрес и подключение базы
npx layero@latest deploy --name layero-uptime --address my-uptime --db uptime

# какие адреса проверять — и деплой, чтобы переменные применились
npx layero@latest env set "TARGETS=https://example.com,https://example.org"
npx layero@latest deploy

# режим «Всегда включено»: цена подтверждается явно
npx layero@latest always-on on basic --confirm-price 590
```

Цена — для организации с тарифом Pro; без Pro CLI покажет свою. Без
`--confirm-price` команда ничего не заказывает, только показывает цену.

## Настройки

| Переменная | По умолчанию | Что делает |
|---|---|---|
| `TARGETS` | — | Адреса через запятую. Убранные из списка удаляются при запуске вместе с историей. |
| `CHECK_INTERVAL` | `1m` | Как часто проверять: `30s`, `5m`. Не чаще 10 секунд. |
| `CHECK_TIMEOUT` | `10s` | Сколько ждать ответа. |
| `STATUS_TITLE` | «Статус сайтов» | Заголовок страницы статуса. |
| `TELEGRAM_BOT_TOKEN`, `TELEGRAM_CHAT_ID` | — | Уведомления: токен бота от [@BotFather](https://t.me/BotFather) и id чата. |
| `LAYERO_DATABASE_URL` | — | Строка подключения. Задаёт платформа, когда база подключена к проекту. |

Сайт считается упавшим, если не ответил за `CHECK_TIMEOUT` или ответил 5xx.
История хранится 7 дней.

## Запуск у себя

```bash
docker build -t layero-uptime .
docker run --rm -p 8080:8080 \
  -e LAYERO_DATABASE_URL=postgres://… \
  -e TARGETS=https://example.com \
  layero-uptime
```

## Лицензия

MIT.
