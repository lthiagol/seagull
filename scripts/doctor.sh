#!/bin/sh
# doctor.sh — read-only dependency check for seagull (house doctor pattern).
# Only inspects: PATH lookups, --version queries, config presence.
# Never installs, upgrades, warms caches, or touches anything else.
#
# Version floors come from the manifests (go.mod), never hardcoded.
# Deps without a manifest floor are presence-checked with the floor "-".
#
# Usage: scripts/doctor.sh [-q]   (-q prints only unmet rows)
set -u

quiet=0
[ "${1:-}" = "-q" ] && quiet=1

fail=0
print_row() { # mark name found floor why
	if [ "$1" = "✓" ] && [ "$quiet" = 1 ]; then return; fi
	printf '%s %-10s %-14s %-10s %s\n' "$1" "$2" "$3" "$4" "$5"
}

# ---- build ---------------------------------------------------------------
printf 'build:\n'

# go: floor from go.mod ("go 1.27" style)
go_floor=$(awk '/^go [0-9]/ {print $2; exit}' go.mod 2>/dev/null)
go_floor=${go_floor:-unknown}
if command -v go >/dev/null 2>&1; then
	go_ver=$(go env GOVERSION 2>/dev/null | sed 's/^go//')
	if [ -n "$go_floor" ] && [ "$go_floor" != unknown ] && [ "$(printf '%s\n' "$go_floor" "$go_ver" | sort -V | head -1)" = "$go_floor" ]; then
		print_row ✓ go "$go_ver" ">= $go_floor" "toolchain to build; floor from go.mod"
	else
		print_row ✗ go "${go_ver:-?}" ">= $go_floor" "toolchain below the go.mod floor"
		fail=1
	fi
else
	print_row ✗ go missing ">= $go_floor" "toolchain to build; floor from go.mod"
	fail=1
fi

# git: build (version stamping) and runtime (desired-state source)
if command -v git >/dev/null 2>&1; then
	print_row ✓ git "$(git --version | awk '{print $3}')" - "checkout sources; version stamping"
else
	print_row ✗ git missing - "checkout sources; version stamping"
	fail=1
fi

# ---- runtime -------------------------------------------------------------
printf 'runtime:\n'

# docker CLI: the apply engine shells out to it; SDK reads the same env
if command -v docker >/dev/null 2>&1; then
	print_row ✓ docker "$(docker --version | sed 's/Docker version \([^,]*\),.*/\1/')" - "compose pull/up and the SDK use it"
else
	print_row ✗ docker missing - "compose pull/up and the SDK use it"
	fail=1
fi

# compose plugin (v2 CLI syntax is what the applier invokes)
if docker compose version >/dev/null 2>&1; then
	print_row ✓ compose "$(docker compose version --short 2>/dev/null)" "v2" "apply runs \`docker compose pull/up\`"
else
	print_row ✗ compose missing "v2" "apply runs \`docker compose pull/up\`; plugin not installed"
	fail=1
fi

# ---- services ------------------------------------------------------------
printf 'services:\n'

# docker daemon reachable (respects DOCKER_HOST / context, read-only ping)
if docker info >/dev/null 2>&1; then
	daemon=$(docker version --format '{{.Server.Version}}' 2>/dev/null)
	print_row ✓ daemon "${daemon:-?}" - "reconcile targets; honors DOCKER_HOST"
else
	print_row ✗ daemon unreachable - "reconcile targets; is the daemon up and permitted?"
	fail=1
fi

exit $fail
