#!/bin/sh
# Starts catalog + server, then serves the tview client (TUI) in the browser via ttyd.
# Each browser tab at http://localhost:$WEB_PORT is a separate client. Ctrl+C stops everything.
# Settings (JWT_SECRET, ADMIN_TOKEN, ports, ...) come from ./.env, read by every program;
# a variable already exported in the shell wins over the file.
# Everything runs through `go run`; nothing is built into the project directory.
set -e
cd "$(dirname "$0")"

command -v ttyd >/dev/null || { echo "ttyd not found: winget install tsl0922.ttyd" >&2; exit 1; }

WEB_PORT="${WEB_PORT:-7681}"

# PUBLIC=1 is for `tailscale funnel` (README): ttyd asks for TTYD_CREDENTIAL, tabs never
# share a saved sign-in (strangers would otherwise land in each other's account), and the
# server listens on loopback only.
slot=tab
set -- -a # ?arg=<name> reaches the client as a sign-in slot name
if [ "$PUBLIC" = 1 ]; then
	case "$TTYD_CREDENTIAL" in ?*:?*) ;; *) echo "PUBLIC=1 needs TTYD_CREDENTIAL=user:password" >&2; exit 1 ;; esac
	export HTTP_ADDR="${HTTP_ADDR:-127.0.0.1:8080}" TCP_ADDR="${TCP_ADDR:-127.0.0.1:9090}" UDP_ADDR="${UDP_ADDR:-127.0.0.1:9091}"
	slot=
	set -- -c "$TTYD_CREDENTIAL"
fi

go build ./... # compile errors stop here; also warms the cache so each `go run` starts fast

pids=""
# Killing `go run` does not kill the program it started, so on Windows kill the whole process tree.
stop() {
	for p in $pids; do
		if [ -r "/proc/$p/winpid" ]; then taskkill //F //T //PID "$(cat "/proc/$p/winpid")" >/dev/null 2>&1 || true
		else pkill -P "$p" 2>/dev/null || true; kill "$p" 2>/dev/null || true; fi
	done
}
trap stop EXIT INT TERM
go run ./cmd/catalog & pids="$pids $!"
sleep 2
go run ./cmd/server & pids="$pids $!"
sleep 2

echo "MangaHub: http://localhost:$WEB_PORT  (admin token: ADMIN_TOKEN in .env)"
if [ -n "$slot" ]; then
	echo "A tab stays signed in across reloads (F5) until Ctrl+Q. Same URL = same saved account;"
	echo "for a second account open http://localhost:$WEB_PORT/?arg=2 (any name after arg=)."
else
	echo "Public mode: publish with 'tailscale funnel $WEB_PORT'; every tab starts signed out."
fi
# -i 127.0.0.1: keep the writable terminal off the LAN (tailscale funnel proxies to loopback).
# $slot is unquoted on purpose: empty means no argument, so nothing is saved.
ttyd -W -B "$@" -i 127.0.0.1 -p "$WEB_PORT" -t titleFixed=MangaHub go run ./cmd/client $slot
