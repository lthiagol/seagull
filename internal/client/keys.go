package client

import "strings"

// KeySep joins a daemon name to an app, draft, preview or host name in a
// multi-daemon snapshot: "lakeside/web". Daemon names never contain it, so
// the first one splits the key; app names may.
const KeySep = "/"

// Key is the identity of a named thing on a daemon in a multi-daemon
// snapshot. An empty daemon (a single-daemon client) keeps the bare name, so
// the single-daemon wire form is unchanged.
func Key(daemon, name string) string {
	if name == "" || daemon == "" {
		return name
	}
	return daemon + KeySep + name
}

// Split undoes Key: the daemon ("" for a bare name) and the name.
func Split(key string) (daemon, name string) {
	d, n, ok := strings.Cut(key, KeySep)
	if !ok {
		return "", key
	}
	return d, n
}
