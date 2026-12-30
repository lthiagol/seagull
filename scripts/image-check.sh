#!/bin/sh
# Starts both images before a release publishes them (make image-check):
#
#   image-check.sh IMAGE SSH-IMAGE VERSION
#
# In IMAGE it runs seagull, git and docker compose. To SSH-IMAGE it logs in with
# a key made here. Nothing is mounted and no port is published, so it also works
# from a CI job container, whose own files and ports the daemon does not see.
set -eu
image=${1:?usage: image-check.sh IMAGE SSH-IMAGE VERSION}
ssh_image=${2:?usage: image-check.sh IMAGE SSH-IMAGE VERSION}
version=${3:?usage: image-check.sh IMAGE SSH-IMAGE VERSION}
run="seagull-suite-$$-$(date +%s)" # a name that docker-suite.sh sweeps after a crash

die() {
	echo "image-check: $*" >&2
	exit 1
}
trap 'docker rm -f -v "$run-ssh" "$run-client" >/dev/null 2>&1 || true' EXIT
trap 'exit 1' HUP INT TERM

got=$(docker run --rm "$image" -version)
echo "$got"
[ "$got" = "seagull $version" ] || die "$image is not version $version"
docker run --rm --entrypoint git "$image" --version
docker run --rm --entrypoint docker "$image" compose version

# The client is the seagull image, which has ssh. The server shares its network,
# and has the rights compose.yaml gives it.
docker run -d --name "$run-client" --entrypoint sleep "$image" 300 >/dev/null
docker exec "$run-client" ssh-keygen -q -t ed25519 -N '' -f /tmp/key
key=$(docker exec "$run-client" cat /tmp/key.pub)
docker run -d --name "$run-ssh" --network "container:$run-client" -v /keys -e SSH_PUBLIC_KEY="$key" \
	--cap-drop ALL --cap-add SETUID --cap-add SETGID --cap-add SYS_CHROOT \
	--security-opt no-new-privileges:true "$ssh_image" >/dev/null

# No seagull runs behind it, so a login that works ends in the relay's own error.
n=0
while :; do
	out=$(docker exec "$run-client" ssh -n -i /tmp/key -p 2222 -o BatchMode=yes -o ConnectTimeout=5 \
		-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null seagull@127.0.0.1 2>&1) || true
	case $out in
	*'no socket at /run/seagull/seagull.sock'*) break ;;
	esac
	n=$((n + 1))
	if [ $n -ge 30 ]; then
		echo "$out" >&2
		docker logs "$run-ssh" >&2 || true
		die "no ssh login to $ssh_image"
	fi
	sleep 1
done
docker exec "$run-ssh" socat -V >/dev/null || die "socat does not run in $ssh_image"
echo "ssh login: ok"
