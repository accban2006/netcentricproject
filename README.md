# MangaHub

Run guide for the three MangaHub programs. The project brief calls the server
"MangaHub Backend" and the client the "TUI":

| Program | Brief name | Role |
|---|---|---|
| `cmd/catalog` | Manga Catalog Service | gRPC service with its own `catalog.db` |
| `cmd/server` | MangaHub Backend | Gin HTTP + WebSocket, TCP hub, UDP alerts; `backend.db`, `chat.db` |
| `cmd/client` | TUI client | tview terminal client, one per user/session |

## Prerequisites

- Go 1.26 or later (required by `modernc.org/sqlite` v1.62.0; no CGO needed).
  Every program runs with `go run`; nothing has to be built first.
- Only to regenerate the gRPC stubs: `protoc` 27.x, `protoc-gen-go` v1.34.2,
  `protoc-gen-go-grpc` v1.4.0 (`PROTOC=/path/to/protoc sh gen.sh`). The
  generated stubs are already in `gen/catalogpb/`.

## Commands to launch each process

Run all commands from this directory (`mangahub/`), one terminal each, in this
order: catalog, then server, then one client per user.

```sh
go run ./cmd/catalog
go run ./cmd/server
go run ./cmd/client
```

Every program reads `./.env` (in `mangahub/`, the directory you run from) for
any variable not already set in the environment. Create it once from the sample
and fill in `JWT_SECRET` and `ADMIN_TOKEN`:

```sh
cp .env.example .env
```

`start.sh`, the VS Code tasks and plain `go run` all use this file. A variable
set in the shell still wins, e.g. `$env:HTTP_ADDR=":18080"; go run ./cmd/server`.
`.env` holds secrets: it is in `.gitignore`, keep it out of the submission.

In the client press F1 for help, key bindings and connection status; Ctrl+Q quits.

`JWT_SECRET` and `ADMIN_TOKEN` must be at least 16 characters. Without
`JWT_SECRET` the server uses a random secret per run (tokens stop working after
a restart; sign in again). Without `ADMIN_TOKEN` the admin release route
answers 403.

Chapter release (there is no admin screen and no admin account): any signed-in
user's JWT plus the `X-Admin-Token` header.

```sh
curl -d '{"username":"alice","password":"secret123"}' http://127.0.0.1:8080/api/auth/login   # {"token":"..."}
curl -X POST -H "Authorization: Bearer <token>" -H "X-Admin-Token: <ADMIN_TOKEN>" -d '{"chapter":1101}' http://127.0.0.1:8080/api/admin/manga/one-piece/release
```

`chapter` is the new `total_chapters` and must be higher than the current one
(One Piece is seeded with 1100, so use 1101 first, then 1102, 1103 ...).

`go run ./cmd/client` without arguments saves nothing. With an argument (any
name, e.g. `go run ./cmd/client 2`) the sign-in is kept under that name and
reused on the next start until Ctrl+Q in the client; use a different name per
account.

VS Code (workspace `netcentricproject/`, tasks in `../.vscode/tasks.json`): the
default build task (Ctrl+Shift+B) "MangaHub: catalog + server" runs both with
`go run` (settings from `.env`); then run the task "MangaHub: client" once per
client.

## Sharing over Tailscale

The server has no TLS of its own, so do not open its ports on the internet
directly; let Tailscale carry the traffic. Install Tailscale on the host and
sign in. There are two ways, depending on who connects.

### A. Tailnet: native clients on other machines (all five protocols)

For people whose devices are in your tailnet, or who got the host through
Tailscale "Share" (machine sharing). The host runs catalog and server as above
(the catalog stays on loopback). Each other machine needs Go, this folder, and
one variable:

```powershell
$env:SERVER_URL="http://<host-name>:8080"; go run ./cmd/client   # <host-name>: MagicDNS name, or the address from `tailscale ip -4`
```

TCP and UDP then go to the same host (ports 9090 and 9091). UDP alerts work
because the tailnet carries UDP. On a Windows host allow the ports for tailnet
addresses only (admin PowerShell, once). A port rule is needed because `go run`
builds the programs into a new temporary path each time:

```powershell
New-NetFirewallRule -DisplayName "MangaHub tailnet TCP" -Direction Inbound -Protocol TCP -LocalPort 8080,9090 -RemoteAddress 100.64.0.0/10 -Action Allow
New-NetFirewallRule -DisplayName "MangaHub tailnet UDP" -Direction Inbound -Protocol UDP -LocalPort 9091 -RemoteAddress 100.64.0.0/10 -Action Allow
```

The server listens on every interface by default. To keep it off the LAN, set
`HTTP_ADDR`, `TCP_ADDR`, `UDP_ADDR` to `<tailscale IP>:<port>`; a client on the
host itself then also needs `SERVER_URL=http://<tailscale IP>:8080`.

### B. Funnel: anyone on the internet, in a browser

Tailscale Funnel only forwards HTTPS/TCP on ports 443, 8443 and 10000, and no
UDP, so native clients cannot use it. Instead the host runs everything plus
the browser terminal of `start.sh`, and only that terminal is published (needs
Git Bash, `ttyd`, and Funnel enabled for the tailnet; the CLI prints a link if
it is not):

```sh
PUBLIC=1 TTYD_CREDENTIAL=guest:<password> sh start.sh   # terminal 1
tailscale funnel 7681                                   # terminal 2; prints https://<host>.<tailnet>.ts.net, Ctrl+C stops publishing
```

`PUBLIC=1` makes ttyd ask for `TTYD_CREDENTIAL` (HTTP basic auth, give it only
to your users), starts every tab signed out with nothing saved (otherwise
visitors on the same URL would share one saved sign-in), and binds the server
to loopback. Each tab runs one client process on the host, so the host pays
for every visitor. The admin token is printed in terminal 1; release chapters
with the `curl` command above on the host.

## Ports

| Program | Variable | Default |
|---|---|---|
| server | `HTTP_ADDR` (HTTP API and WebSocket `/ws`) | `:8080` |
| server | `TCP_ADDR` (progress sync) | `:9090` |
| server | `UDP_ADDR` (new-chapter alerts) | `:9091` |
| catalog | `GRPC_ADDR` (loopback only: the gRPC API has no authentication) | `127.0.0.1:9092` |
| server | `CATALOG_ADDR` (where the catalog is) | `127.0.0.1:9092` |
| client | `SERVER_URL`, `TCP_ADDR`, `UDP_ADDR` (a port-only value means "on the `SERVER_URL` host") | `http://127.0.0.1:8080`, `:9090`, `:9091` |

All settings are environment variables, filled from `./.env` when unset there.
`.env.example` lists every variable with its default (database paths, timeouts,
token lifetime).

## Required services

Only the three programs above. No database server, broker or Docker is needed.

- The catalog imports `data/manga_seed.json` (32 manga, 12 genres) on first
  start, only into an empty catalog.
- The server reaches the catalog only over gRPC; the client reaches everything
  through the server (HTTP, TCP, UDP, WebSocket), never gRPC.
- The SQLite files `catalog.db`, `backend.db` and `chat.db` are created in the
  working directory and survive restarts. For a fresh start, stop the programs
  and delete the three files.

## Demo accounts

No accounts are seeded. Register them on the client Login screen, for example
`alice`, `bob` and `charlie` with password `secret123`. Usernames are 3-32
letters, digits or underscore; passwords 6-72 characters.

## Known limitations

- The catalog must be started from this directory (or with `CATALOG_SEED` set to
  an absolute path) the first time, so it can find the seed file.
- Search matches any part of a title, but author, genres and status only as
  whole words (case-insensitive for ASCII letters): `ch` finds Bleach, not
  Haruichi Furudate's Haikyu!!.
- Usernames are case-sensitive: `Alice` and `alice` are different accounts.
- Library entries cannot be removed.
- With the catalog stopped, manga search and progress updates answer
  503 "Catalog service unavailable"; the library list still loads but without
  titles.
- Right after the catalog comes back, requests can still get 503 for up to
  about 3.6 s while gRPC waits out its reconnect backoff.
- A token whose user no longer exists (for example after deleting `backend.db`
  while keeping the same `JWT_SECRET`) is rejected with 401 "session expired,
  sign in again"; quit with Ctrl+Q and register again. Tokens cannot be revoked
  one by one: an old token whose user id matches a newly registered user acts as
  that user until it expires (`TOKEN_TTL`, 24 h).
- A client that loses TCP or WebSocket reconnects with backoff; TCP progress
  events sent while it was disconnected are not replayed (the library reloads).
- UDP alerts are best-effort: an alert sent while a client is unsubscribed,
  offline or within 10 s after a server restart is lost and not resent.
  Alerts go to every subscriber, not only users who have the manga.
- Received alerts (last 100) are kept per account on the client machine in
  `<user config dir>/mangahub/alert-history-<hex username>.json`. A new
  account starts empty.
- Chat history replay sends only the last 50 messages of a room. The client
  shows one room at a time.
- Redis (optional F07) is not implemented.
- Tests: `go test ./...` and `go test -race ./...` (the race detector needs
  CGO and gcc); the client package takes about 35 s.
