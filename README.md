<p align="center"><b>Eva Manager</b> — веб-панель для серверов на Xray-core и AmneziaWG</p>

# Eva Manager

Открытая панель для своего VPN-сервера на [Xray-core](https://github.com/XTLS/Xray-core)
и [AmneziaWG](https://github.com/amnezia-vpn/amneziawg-go):
пользователи с лимитами и сроками, инбаунды без ручной правки JSON, подписки
для клиента [VPN4Eva](https://github.com/lyovkindanil/Vpn4Eva) и других
клиентов с форматом v2rayN, ключи `vpn://` для приложения AmneziaVPN.

> Статус: **этап 5 выполнен**. Есть VLESS Reality (с VLESS
> Encryption по желанию), VLESS TLS (TCP Vision, WebSocket, gRPC),
> Hysteria2 (с маскировкой salamander по желанию), AmneziaWG 2.0 и обычный
> WireGuard; сертификаты Let's Encrypt для домена; дополнительный конфиг
> Xray для опытных; пользователи с трафиком, лимитами и сроками,
> подписки, веб-интерфейс со входом по паролю и QR-кодами, установка одной
> командой и несколько серверов под одной панелью (агент на каждом).
> План: [docs/plan.md](docs/plan.md).

Главное отличие от 3x-ui — надёжность: конфиг Xray и ссылки строятся из
одной модели, каждая ссылка в CI проверяется парсером VPN4Eva и настоящим
подключением, а конфиг до применения проходит `xray run -test`.

## Как устроено

```
браузер ──HTTP──▶ eva-manager (Go, один бинарник)
                    ├─ веб-интерфейс (React, встроен)
                    ├─ SQLite или PostgreSQL
                    ├─ xray (дочерний процесс) ◀──gRPC 127.0.0.1──
                    ├─ eva-manager awg-run на интерфейс ◀──UAPI-сокет──
                    │    (amneziawg-go: awg0, NAT)
                    └─ HTTPS, mTLS ──▶ eva-manager agent (другие серверы)
                                         ├─ xray
                                         └─ eva-manager awg-run
```

Подробнее: [docs/architecture.md](docs/architecture.md).

## Установка на сервер

Ubuntu, Debian и другие Linux с systemd, amd64 или arm64:

```sh
curl -fsSL https://raw.githubusercontent.com/lyovkindanil/Eva_Manager/main/install.sh | sudo sh
```

Скрипт скачивает последний выпуск (сверяет SHA-256), ставит панель и Xray
в `/usr/local/lib/eva-manager`, создаёт пользователя `eva` и службу
`eva-manager`, включает `ip_forward` для AmneziaWG и печатает токен первого
входа. Служба работает не от root: ей даны только права на сеть
(`CAP_NET_ADMIN`, `CAP_NET_BIND_SERVICE`). Повторный запуск обновляет
программу, данные (`/var/lib/eva-manager`) и настройки
(`/etc/eva-manager/env`) остаются. Параметры — `--version 1.2.3`,
`--file архив.tar.gz` (архив из `make dist`), `--no-start`, `--uninstall`:
`curl … | sudo sh -s -- --version 1.2.3`.

Панель слушает `127.0.0.1:8080` — откройте её через SSH-туннель:

```sh
ssh -L 8080:127.0.0.1:8080 root@ваш-сервер
# и в браузере http://127.0.0.1:8080
```

При первом входе панель спросит токен (`sudo eva-manager token`) и
предложит задать имя и пароль администратора. Подписки отдаются наружу на
порту 2096 (`EVA_SUB_LISTEN` в `/etc/eva-manager/env`); внешний адрес
подписок задаётся в Настройках панели. Забыли пароль:
`sudo eva-manager admin passwd`.

**Рядом с другой панелью** (3x-ui, Hiddify, wg-easy). Если порты 8080
или 2096 уже заняты, скрипт спросит «Стандартные порты заняты.
Использовать свободные порты?» и возьмёт следующие свободные (без вопроса —
с `--yes`, свои — `--listen 127.0.0.1:8090 --sub-port 2097`). Порты и
подсети подключений панель подбирает сама: VLESS — 443, а если он занят, 8443,
2053, 2083…; Hysteria2 — так же, но по UDP (UDP 443 не мешает VLESS на TCP 443); AmneziaWG — 51820 или следующий свободный UDP-порт (wg-easy
тоже занимает 51820) и подсеть, не пересекающаяся с сетями системы. Порт,
заданный вручную и занятый другой программой, панель не примет.

## Несколько серверов

Панель стоит на одном сервере, на остальные ставится агент — тот же
бинарник в режиме `eva-manager agent`. В панели: «Серверы» → «Добавить
сервер» (название, IP или домен) — панель покажет команду установки с
ключом:

```sh
curl -fsSL https://raw.githubusercontent.com/lyovkindanil/Eva_Manager/main/install.sh | sudo sh -s -- --agent eva1_…
```

или Docker:

```sh
docker run -d --name eva-agent --restart unless-stopped --network host --cap-add NET_ADMIN \
  --device /dev/net/tun -v eva-agent:/var/lib/eva-manager -e EVA_AGENT_KEY=eva1_… \
  ghcr.io/lyovkindanil/eva-manager:latest agent
```

(есть и `docker-compose.agent.yml`). Откройте порт агента 7443/tcp для
адреса панели — через полминуты сервер станет «В сети». Дальше подключения
на нём создаются на вкладке «Подключения» (выбор сервера), пользователи
получают доступ ко всем серверам, подписка содержит ссылки на каждый, трафик
со всех серверов складывается в общий счётчик пользователя.

Агент хранит последнее состояние на диске: если панель недоступна, сервер
продолжает пускать тех же пользователей. Ключ подключения — пропуск
к серверу: панель и агент проверяют ключи друг друга (mTLS с закреплёнными
ключами), чужая панель агентом не управляет. Утёк ключ — «Новый ключ» и
переустановка агента. Из консоли: `eva-manager node add | list | install | del`.

## Запуск в Docker

```sh
git clone https://github.com/lyovkindanil/Eva_Manager && cd Eva_Manager
docker compose up -d
```

Панель слушает только `127.0.0.1:8080` (туннель — как выше), токен первого
входа: `docker compose exec eva-manager eva-manager token`.

AmneziaWG в контейнере требует `cap_add: [NET_ADMIN]` и `/dev/net/tun` —
они уже в `docker-compose.yml`. Права получает только процесс AmneziaWG
(`eva-awg`), сама панель работает без них.

С PostgreSQL вместо SQLite: раскомментируйте `EVA_DATABASE_URL` в
`docker-compose.yml` и запустите `EVA_DB_PASSWORD=… docker compose --profile postgres up -d`.

## Первые шаги

В веб-интерфейсе: «Подключения» → добавить VLESS Reality, Hysteria2 и (или)
AmneziaWG, «Пользователи» → добавить пользователя. На странице пользователя —
ссылка подписки, ссылки каждого подключения, файл `.conf` для AmneziaWG и
QR-коды для телефона.

То же из командной строки:

```sh
# в Docker — через docker compose exec eva-manager eva-manager …
eva-manager inbound add --name NL-1 --host vpn.example.com   # VLESS Reality
eva-manager inbound add --protocol hysteria2 --name NL-HY --host vpn.example.com --obfs  # Hysteria2, UDP 443
eva-manager inbound add --protocol vless-tls --transport ws --acme --name NL-WS --host vpn.example.com  # VLESS TLS, Let's Encrypt
eva-manager awg add --plain --name WG --host vpn.example.com  # обычный WireGuard
eva-manager awg add --name "NL AWG" --host vpn.example.com     # AmneziaWG, UDP 51820 или свободный
eva-manager apply                                              # применить сразу (иначе за 30 с)
eva-manager user add --name danil --limit-gb 100 --days 30     # ссылки, vpn:// и подписка
eva-manager user conf --name danil > danil.conf                # файл для AmneziaVPN / AmneziaWG
```

На сервере откройте порты инбаундов (VLESS — TCP, Hysteria2 — UDP),
AmneziaWG и WireGuard (UDP), подписок (TCP 2096), а для сертификатов
Let's Encrypt — TCP 80 (на нём сервер проходит проверку домена; A-запись
домена должна указывать на этот сервер).

## Сборка

Нужны Go (версия из `go.mod`, toolchain подтянется сам) и Node.js 22.

```sh
make build   # интерфейс + bin/eva-manager
make xray    # Xray из XRAY_VERSION → bin/xray (SHA-256 сверяется)
make run     # панель с данными в bin/data
make test    # тесты
make dist    # архивы выпуска для install.sh → bin/dist
make docker  # образ
```

Тесты с PostgreSQL и настоящим Xray (так их гоняет CI):

```sh
EVA_TEST_POSTGRES_URL=postgres://eva:eva@127.0.0.1:5432/eva_test?sslmode=disable \
EVA_TEST_XRAY_BIN=$PWD/bin/xray/xray \
go test ./...
```

Тестам с настоящим интерфейсом AmneziaWG нужен root (без него они
пропускаются; CI запускает их через sudo):

```sh
sudo -E env "PATH=$PATH" go test -run 'TestRun$|TestAWGServer' ./internal/awg/ ./internal/e2e/
```

## Настройки

| Переменная | По умолчанию | Что это |
|---|---|---|
| `EVA_DATA_DIR` | `/var/lib/eva-manager` | Каталог данных: база SQLite, конфиг Xray |
| `EVA_DATABASE_URL` | `sqlite://$EVA_DATA_DIR/eva.db` | `sqlite:///путь` или `postgres://…` |
| `EVA_LISTEN` | `127.0.0.1:8080` | Адрес панели |
| `EVA_XRAY_BIN` | `xray` из `PATH` | Путь к Xray |
| `EVA_XRAY_API` | `127.0.0.1:10085` | gRPC API Xray, только loopback |
| `EVA_SUB_LISTEN` | — | Отдельный адрес только для подписок `/sub/…`, например `0.0.0.0:2096`, когда панель слушает 127.0.0.1 |
| `EVA_SUB_URL` | — | Внешний адрес подписок для ссылок, например `https://vpn.example.com:2096` |
| `EVA_AWG_SOCKET_DIR` | `/var/run/amneziawg` | UAPI-сокеты интерфейсов AmneziaWG (там их видит `awg show`) |
| `EVA_TOKEN` | из `$EVA_DATA_DIR/admin.token` | Токен администратора для `eva-manager apply` |
| `EVA_MODE` | `serve` | Команда без аргументов: `agent` — агент (так его запускает служба) |
| `EVA_AGENT_KEY` | из `$EVA_DATA_DIR/agent.key` | Агент: ключ подключения `eva1_…` из панели (запоминается в `agent.key`) |
| `EVA_AGENT_LISTEN` | `0.0.0.0:7443` | Агент: адрес, на котором он ждёт панель |
| `EVA_ACME_DIR` | Let's Encrypt | Другой центр сертификатов ACME, например staging Let's Encrypt |
| `EVA_ACME_HTTP` | `:80` | Где слушать проверку HTTP-01 Let's Encrypt |
| `EVA_ACME_CA` | — | Дополнительный корень для HTTPS центра (тесты) |

Вход в веб-интерфейс — по имени и паролю (argon2id), сессия 14 дней в
cookie `HttpOnly`, `SameSite=Strict`; после 5 неудачных попыток за 5 минут
вход с этого адреса блокируется. Для скриптов API (`/api/…`) принимает и
заголовок `Authorization: Bearer <токен>`: токен создаётся при первом
запуске в `$EVA_DATA_DIR/admin.token` (права 0600), напечатать его —
`eva-manager token`. Им же подтверждается мастер первого запуска, так что
открытую наружу панель до настройки не захватить. Панель по HTTP без TLS
лучше держать на 127.0.0.1, а наружу открывать только подписки
(`EVA_SUB_LISTEN`).

Команды: `eva-manager serve` (по умолчанию), `agent`, `node`, `inbound`, `awg`, `user`,
`apply`, `admin passwd`, `token`, `migrate`, `xray-config`, `version` — `eva-manager help`.

## Лицензия

[GPL-3.0](LICENSE), как у клиента VPN4Eva. Xray-core — MPL-2.0.
