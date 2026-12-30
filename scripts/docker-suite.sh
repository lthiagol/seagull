#!/bin/sh
# Runs the real-Docker tests on the daemon the docker CLI reaches (DOCKER_HOST
# or the default socket). The tests run in containers on that daemon, with its
# socket, its network and one work folder at the same path on both sides, so
# the bind mounts and loopback ports of the test apps are the ones the tests
# see. This also works from a CI job container, whose own files and ports the
# daemon does not see.
#
# SWEEP=1 first removes what a crashed run left behind (containers, networks
# and volumes with the tests' own names). Only for a daemon that nothing else
# uses these names on, such as the CI runner's.
set -eu
cd "$(dirname "$0")/.."

RUN="seagull-suite-$$-$(date +%s)"
WORK="/tmp/$RUN" # on the daemon's side
IMAGES="busybox:1.37 nginx:1.26-alpine nginx:1.27-alpine docker:28-dind docker:29-dind"

# The daemon's path of its socket: in a CI job container it is the source of
# the socket's mount, elsewhere it is the socket the CLI uses.
socket() {
	docker inspect "$(hostname)" --format \
		'{{range .Mounts}}{{if eq .Destination "/var/run/docker.sock"}}{{.Source}}{{end}}{{end}}' 2>/dev/null | grep . && return
	h="${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}"
	case "$h" in
	unix://*) echo "${h#unix://}" ;;
	*) echo "docker-suite: needs a daemon on a unix socket, not $h" >&2; return 1 ;;
	esac
}

# Everything the tests create starts with one of these names (six random digits
# or a time in nanoseconds).
NAMES='^(orc-(docker|named|ssh-host)-[0-9]{6}|inv-[0-9]{19}-|hc-[0-9]{19}$|seagull-suite-[0-9]+-)'

sweep() {
	docker ps -a --format '{{.Names}}' | grep -E "$NAMES" | xargs -r docker rm -f -v
	docker network ls --format '{{.Name}}' | grep -E "$NAMES" | xargs -r docker network rm
	docker volume ls --format '{{.Name}}' | grep -E "$NAMES" | xargs -r docker volume rm
	docker images --format '{{.Repository}}' | grep -E "$NAMES" | xargs -r docker rmi -f
	docker run --rm -v /tmp:/host busybox:1.37 find /host -maxdepth 1 -name 'seagull-suite-*' -exec rm -rf {} +
}

# leftovers lists what the tests left: a killed test does not clean up.
leftovers() {
	docker ps -a --format 'container {{.Names}}'
	docker network ls --format 'network {{.Name}}'
	docker volume ls --format 'volume {{.Name}}'
}

pull() {
	for try in 1 2 3 4; do
		docker pull -q "$1" && return
		sleep $((try * 5))
	done
	echo "docker-suite: cannot pull $1" >&2
	return 1
}

ctx=""
cleanup() {
	docker ps -aq --filter "name=^$RUN-" | xargs -r docker rm -f -v >/dev/null || true
	docker run --rm -v /tmp:/host busybox:1.37 rm -rf "/host/$RUN" || true
	docker rmi -f "$RUN" >/dev/null 2>&1 || true
	[ -z "$ctx" ] || rm -rf "$ctx"
	left="$(leftovers | grep -E "^[a-z]+ ${NAMES#^}" || true)"
	[ -z "$left" ] || printf 'docker-suite: test leftovers on this daemon (SWEEP=1 removes them):\n%s\n' "$left" >&2
}

SOCK="$(socket)"
echo "daemon $(docker version --format '{{.Server.Version}}'), socket $SOCK"
[ "${SWEEP:-}" != 1 ] || sweep
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

for i in $IMAGES; do
	docker image inspect "$i" >/dev/null 2>&1 || pull "$i"
done

ctx="$(mktemp -d)"
arch="$(docker version --format '{{.Server.Arch}}')"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$ctx/scenarios" ./test/scenarios
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$ctx/runtime" ./internal/runtime/docker
docker save -o "$ctx/busybox.tar" busybox:1.37
docker build -q --provenance=false -t "$RUN" -f - "$ctx" <<'D'
FROM docker:29-dind
RUN apk add --no-cache git openssh-client openssh-keygen
COPY scenarios runtime busybox.tar /suite/
D

# start NAME PROGRAM TESTS [SKIP]: one part of the suite, in its own container.
start() {
	docker run -d --name "$RUN-$1" --network host -e TMPDIR="$WORK" -w "$WORK" --entrypoint "/suite/$2" \
		-e DOCKER_HOST=unix:///var/run/docker.sock -v "$SOCK:/var/run/docker.sock" -v "$WORK:$WORK" \
		"$RUN" -test.v -test.timeout 20m -test.run "$3" ${4:+-test.skip "$4"} >/dev/null
}

# start_own NAME TESTS: a part in a container with a daemon of its own, for the
# scenario that needs a shared mount (bind propagation), which the work folder
# is not on every daemon. Its image comes with it, so it pulls nothing.
start_own() {
	docker run -d --name "$RUN-$1" --privileged -e DOCKER_TLS_CERTDIR= --entrypoint sh "$RUN" -c '
		mount --make-rshared /
		dockerd-entrypoint.sh >/tmp/dockerd.log 2>&1 &
		n=0
		until docker info >/dev/null 2>&1; do
			n=$((n + 1))
			[ $n -lt 90 ] || { cat /tmp/dockerd.log; exit 1; }
			sleep 1
		done
		docker load -q -i /suite/busybox.tar
		exec /suite/scenarios -test.v -test.timeout 5m -test.run "$1"' sh "$2" >/dev/null
}

# passed PART LOG: the part's tests ran and passed. Go also reports a pass when
# a scenario pattern matches nothing, so a scenario must be among the passes. A
# test that cannot reach its daemon or image skips; here that is a failure.
passed() {
	case "$1" in
	runtime) want='^--- PASS' ;;
	own-daemon) want='^ +--- PASS: .*/volume-forms-are-stable ' ;;
	*) want='^ +--- PASS: .*/' ;;
	esac
	echo "$2" | grep -qE "$want" && ! echo "$2" | grep -q '^--- SKIP'
}

# check NAME...: waits for the parts and prints their results, or the whole log
# of one that failed.
failed=0
check() {
	for part in "$@"; do
		code="$(docker wait "$RUN-$part")"
		log="$(docker logs "$RUN-$part" 2>&1)"
		echo "== $part"
		if [ "$code" != 0 ] || ! passed "$part" "$log"; then
			echo "$log"
			echo "== $part FAILED (exit $code)"
			failed=1
		else
			echo "$log" | grep -E '^ *--- '
		fi
	done
}

# A new top-level test needs a part of its own below.
known='TestScenariosDocker TestScenariosDockerRecorded TestScenariosDockerSSHHost'
all="$(docker run --rm --entrypoint /suite/scenarios "$RUN" -test.list '^TestScenariosDocker' | sort | xargs)"
if [ "$all" != "$known" ]; then
	echo "docker-suite: the real-Docker tests are now \"$all\"; give the new ones a part here" >&2
	exit 1
fi

# The scenarios, by first letter, in three parts of about the same length.
S='^TestScenariosDocker$/^docker$'
own="$S/^volume-forms-are-stable\$"
last="$S/^volumes\$"
start a-d scenarios "$S/^[a-d]"
start e-q scenarios "$S/^[e-q]"
start r-z scenarios "$S/^[^a-q]" "$own|$last"
start_own own-daemon "$S/^(volume-forms-are-stable|volumes)\$"
start ssh scenarios '^TestScenariosDockerSSHHost$'
start recorded scenarios '^TestScenariosDockerRecorded$'
start runtime runtime 'Daemon$' # a test there that needs a daemon ends in Daemon
check a-d e-q r-z own-daemon ssh recorded runtime

# No scenario may leave a volume behind: checked once all of them are done.
start volumes scenarios "$last"
check volumes
exit $failed
