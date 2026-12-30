# The ssh door to a seagull container, for hosts whose own ssh is no use (a NAS):
# sshd that only relays to seagull's socket. No shell, no docker, no seagull.
# Build from the repo root: make image-ssh
FROM alpine:3.23 AS base

# The build machine's own apk fills the target's root, so another PLATFORM needs
# no emulation. That rules out package scripts: the users are written here.
FROM --platform=$BUILDPLATFORM alpine:3.23 AS build
COPY --from=base / /out
# Group 0 is the socket's (root in both containers, mode 0660). "*" and not "!":
# sshd refuses a locked account, also for a key.
RUN apk add --root /out --arch "$(cat /out/etc/apk/arch)" --no-cache --no-scripts openssh-server socat \
    && printf '%s\n' 'sshd:x:22:22:sshd:/var/empty:/sbin/nologin' 'seagull:x:1000:0::/home/seagull:/bin/sh' >>/out/etc/passwd \
    && printf '%s\n' 'sshd:x:22:' >>/out/etc/group \
    && printf '%s\n' 'sshd:!::0:::::' 'seagull:*::0:::::' >>/out/etc/shadow \
    && install -d -m 0755 /out/var/empty && install -d -m 0755 -o 1000 -g 0 /out/home/seagull

FROM scratch
COPY --from=build /out /
COPY --chmod=0644 sshd_config /etc/ssh/sshd_config
COPY --chmod=0755 public-keys relay start /usr/local/bin/
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
EXPOSE 2222
ENTRYPOINT ["start"]
