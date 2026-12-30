#!/bin/sh
# Takes the README's screenshots (docs/images/*.png) of the TUI on the mock runtime: made-up
# hosts and apps, no docker, nothing of yours in the picture. Needs vhs
# (https://github.com/charmbracelet/vhs), curl and the JetBrainsMono Nerd Font.
#
# scripts/screens.sh          take them all
# scripts/screens.sh scene    only start the scene and print how to attach to it
set -eu
cd "$(dirname "$0")/.."
root=$(pwd)
home=$HOME # vhs finds the fonts there
work=$(mktemp -d "${TMPDIR:-/tmp}/sgscreens.XXXXXX")
repos="$work/repos"
bin="$work/bin/seagull"
sock="$work/s.sock"
pid=""
cleanup() {
	[ -z "$pid" ] || kill "$pid" 2>/dev/null || true
	[ -z "$pid" ] || wait "$pid" 2>/dev/null || true
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# The pictures show the version: the last tag, not the commit they were taken at.
CGO_ENABLED=0 GOCACHE="$root/.cache/go-build" go build -ldflags "-X main.version=$(git describe --tags --abbrev=0)" -o "$bin" ./cmd/seagull

# Nothing of the user's: own home, state and git config. The repos are folders in $work;
# git reads them in place of the address the screens show.
export HOME="$work/home" SEAGULL_STATE_DIR="$work/state" XDG_CONFIG_HOME="$work/home/.config" XDG_DATA_HOME="$work/home/.local/share"
mkdir -p "$HOME" "$SEAGULL_STATE_DIR" "$repos"
cat > "$HOME/.gitconfig" <<EOF
[user]
	name = Robin
	email = robin@example.com
[url "file://$repos/"]
	insteadOf = https://git.example.com/stacks/
EOF

commit() { # repo message: commits the compose file on stdin
	d="$repos/$1.git"
	[ -d "$d" ] || git init -q -b main "$d"
	cat > "$d/compose.yaml"
	git -C "$d" add -A
	git -C "$d" commit -qm "$2"
}

shop() { # image-tag of web
	cat <<EOF
services:
  web:
    image: nginx:$1
    restart: unless-stopped
    ports: ["8080:80"]
    environment:
      CHECKOUT: "$2"
      LOG_LEVEL: info
    depends_on: [api, cache]
  api:
    image: node:24-alpine
    restart: unless-stopped
    command: ["node", "server.js"]
    environment:
      DATABASE_URL: postgres://shop@db/shop
  cache:
    image: redis:8.0-alpine
    restart: unless-stopped
  db:
    image: postgres:18-alpine
    restart: unless-stopped
    volumes: ["db:/var/lib/postgresql"]
volumes:
  db: {}
EOF
}
pair() { # web-image port db-image
	cat <<EOF
services:
  web:
    image: $1
    restart: unless-stopped
    ports: ["$2"]
  db:
    image: $3
    restart: unless-stopped
    volumes: ["db:/data"]
volumes:
  db: {}
EOF
}
shop 1.29-alpine v1 | commit shop "shop: first version"
pair ghost:6-alpine 2368:2368 mysql:8.4 | commit blog "blog: ghost 6"
pair wikijs/wiki:2.5 3000:3000 postgres:18-alpine | commit wiki "wiki: first version"
pair photoprism/photoprism:latest 2342:2342 mariadb:11.8 | commit photos "photos: first version"
pair grafana/grafana:12.3.0 3001:3000 prom/prometheus:v3.8.0 | commit metrics "metrics: grafana and prometheus"
pair mattermost/mattermost-team-edition:11.2 8065:8065 postgres:18-alpine | commit chat "chat: first version"
git -C "$repos/shop.git" checkout -qb new-cart
shop 1.29-alpine v2 | sed 's/8080:80/8081:80/' | commit shop "web: try the new cart"
git -C "$repos/shop.git" checkout -q main

app() { # name host autosync
	printf '  - {name: %s, repo: "https://git.example.com/stacks/%s.git", ref: main, path: compose.yaml, host: %s, autoSync: %s}\n' "$1" "$1" "$2" "$3"
}
{
	printf 'theme: macchiato\nhosts:\n  - {name: seashore, runtime: mem}\n  - {name: lakeside, runtime: mem}\n'
	printf 'updates: {enabled: false}\napps:\n'
	app shop seashore false
	app blog seashore true
	app metrics seashore true
	app chat lakeside true
	app photos lakeside false
	app wiki lakeside true
} > "$work/config.yaml"

"$bin" serve -config "$work/config.yaml" -socket "$sock" 2> "$work/log" &
pid=$!
n=0
until [ "$("$bin" app ls -socket "$sock" 2>/dev/null | wc -l)" = 7 ]; do
	n=$((n + 1))
	[ "$n" -lt 100 ] || { cat "$work/log" >&2; exit 1; }
	sleep 0.2
done

# The scene: what is on the hosts, then a commit nobody deployed yet, a stopped app, a preview.
post() { curl -fsS --unix-socket "$sock" -X POST -H 'Content-Type: application/json' -d "$2" "http://seagull/v1/$1" >/dev/null; }
for a in shop blog metrics chat wiki; do "$bin" app sync -socket "$sock" "$a" >/dev/null; done
"$bin" app sync -socket "$sock" photos >/dev/null
post apps/photos/lifecycle '{"action":"stop"}'
shop 1.29.4-alpine v2 | commit shop "web: nginx 1.29.4 and the new checkout"
post apps/shop/refresh '{}'
"$bin" preview new -socket "$sock" shop new-cart -expire 7d >/dev/null
"$bin" app sync -socket "$sock" shop-new-cart >/dev/null
sleep 1

if [ "${1:-}" = scene ]; then
	echo "$bin --attach $sock   (ctrl+c here ends the scene)"
	wait "$pid"
	exit
fi
mkdir -p "$work/docs/images" docs/images
(cd "$work" && unset XDG_DATA_HOME && HOME="$home" SEAGULL_SCREENS_SOCKET="$sock" PATH="$work/bin:$PATH" vhs -q "$root/scripts/screens.tape")
cp "$work"/docs/images/*.png docs/images/
ls -l docs/images
