#!/bin/sh
# Installs seagull from a release: the TUI for this user, the daemon as a systemd
# service, or both. It downloads the build for this machine, checks its sha256
# and, for the daemon, runs `seagull setup`.
#
# SEAGULL_URL and SEAGULL_REPO name another server (GitHub or Gitea) and repo;
# SEAGULL_TOKEN is an access token for a private one.
set -eu

URL=${SEAGULL_URL:-https://github.com}
REPO=${SEAGULL_REPO:-lthiagol/seagull}
BINDIR=${BINDIR:-$HOME/bin}

usage() {
	cat <<EOF
usage: install.sh [tui|daemon|both] [-version vX.Y.Z] [-from DIR] [-yes]

  tui       the terminal UI, into $BINDIR (BINDIR), to attach to your servers
  daemon    the controller as a systemd service (needs docker and root)
  both      the service and the TUI on this machine

  -version  the release to install (default: the latest full release)
  -from     use the files in DIR (make dist) and download nothing
  -yes      do not ask before the service is installed
EOF
}

die() {
	echo "install.sh: $*" >&2
	exit 1
}

# ask PROMPT: one line from the terminal, also under `curl | sh`.
ask() {
	{ printf '%s' "$1" >/dev/tty; } 2>/dev/null || die "no terminal to ask on: see install.sh -h"
	IFS= read -r answer </dev/tty || answer=
}

what='' version='' from='' yes=''
while [ $# -gt 0 ]; do
	case $1 in
	tui | daemon | both) what=$1 ;;
	-version | --version) version=${2:?-version needs a tag} && shift ;;
	-from | --from) from=${2:?-from needs a folder} && shift ;;
	-yes | --yes) yes=1 ;;
	-h | -help | --help) usage && exit 0 ;;
	*) usage >&2 && exit 2 ;;
	esac
	shift
done

case $(uname -s) in
Linux) os=linux ;;
Darwin) os=darwin ;;
*) die "no build for $(uname -s)" ;;
esac
case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) die "no build for $(uname -m)" ;;
esac

if [ -z "$what" ]; then
	ask 'Install what? 1) TUI on this machine  2) daemon (a server)  3) both : '
	case $answer in
	1 | tui) what=tui ;;
	2 | daemon) what=daemon ;;
	3 | both) what=both ;;
	*) die "nothing chosen" ;;
	esac
fi
name=seagull-$os-$arch
if [ "$what" != tui ]; then
	[ $os = linux ] || die "the daemon runs on Linux only; install the tui here"
	[ -d /run/systemd/system ] || die "no systemd here: run the daemon as a container (deploy/container/README.md)"
	command -v docker >/dev/null || die "docker is not installed"
	[ "$what" = both ] || name=seagull-daemon-$os-$arch
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' INT TERM

# get URL FILE: a token goes to curl on stdin, never on a command line.
get() {
	{ [ -z "$token" ] || printf 'header = "Authorization: token %s"\n' "$token"; } | curl -fsSL -K - -o "$2" "$1"
}

if [ -n "$from" ]; then
	cp "$from/$name" "$from/SHA256SUMS" "$tmp/"
else
	command -v curl >/dev/null || die "curl is not installed"
	token=${SEAGULL_TOKEN:-}
	# A token for another server must not go to GitHub.
	if [ -n "$token" ] && [ -z "${SEAGULL_URL:-}" ]; then
		echo "SEAGULL_TOKEN is not used: set SEAGULL_URL to the server it is for" >&2
		token=
	fi
	case $token in
	*[!A-Za-z0-9_-]*) die "SEAGULL_TOKEN is not an access token" ;;
	esac
	case $URL in
	https://github.com) api=https://api.github.com ;;
	*) api=$URL/api/v1 ;;
	esac
	if [ -z "$version" ]; then
		get "$api/repos/$REPO/releases/latest" "$tmp/latest" ||
			die "cannot read the latest release: a private repo needs SEAGULL_TOKEN; or name one with -version"
		version=$(sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' "$tmp/latest")
	fi
	case $version in
	v[0-9]*) ;;
	*) die "not a release: '$version'" ;;
	esac
	echo "downloading $name $version"
	for f in "$name" SHA256SUMS; do
		get "$URL/$REPO/releases/download/$version/$f" "$tmp/$f" || die "cannot download $f of $version"
	done
fi

want=$(awk -v n="$name" '$2 == n { print $1 }' "$tmp/SHA256SUMS")
if command -v sha256sum >/dev/null; then
	have=$(sha256sum "$tmp/$name")
else
	have=$(shasum -a 256 "$tmp/$name")
fi
[ -n "$want" ] && [ "${have%% *}" = "$want" ] || die "$name does not match its checksum"
chmod 0755 "$tmp/$name"
"$tmp/$name" -version

if [ "$what" = tui ]; then
	mkdir -p "$BINDIR"
	# Beside the target, then renamed: a running seagull keeps its own copy.
	cp "$tmp/$name" "$BINDIR/.seagull.new"
	mv -f "$BINDIR/.seagull.new" "$BINDIR/seagull"
	echo "installed $BINDIR/seagull"
	case :$PATH: in
	*":$BINDIR:"*) ;;
	*) echo "add $BINDIR to your PATH" ;;
	esac
	echo "next: list your servers under attach: in ~/.config/seagull/config.yaml, or run seagull --attach ssh://SERVER"
	exit 0
fi

sudo=
[ "$(id -u)" = 0 ] || sudo=sudo
echo "the service needs these steps:"
$sudo "$tmp/$name" setup -print
if [ -z "$yes" ]; then
	ask 'run them? type yes: '
	[ "$answer" = yes ] || die "nothing was installed"
fi
$sudo "$tmp/$name" setup -yes
