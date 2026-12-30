package sync

import (
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

// TestRedactArgvToken: a token is cut at its earliest credential marker and
// the rest becomes "***"; the secret never shows. Inputs include every case
// from the U16 reviews.
func TestRedactArgvToken(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		secrets []string
	}{
		{"--dsn=postgres://app:s3cret@db:5432/x?sslmode=disable&password=p", "--dsn=postgres://***", []string{"s3cret", "password=p"}},
		{"postgres://app:s3cret@db/x", "postgres://***", []string{"s3cret"}},
		{"--url=http://h/?token=abc&x=1", "--url=http://h/?token=***", []string{"abc"}},
		{"http://h/?token=abc&x=1", "http://h/?token=***", []string{"abc"}},
		{"PORT=8080 DB_PASS=hunter2 ./run", "PORT=8080 DB_PASS=***", []string{"hunter2"}},
		{"exec app --password hunter2", "exec app --password ***", []string{"hunter2"}},
		{"API_TOKEN=abc run", "API_TOKEN=***", []string{"abc"}},
		{"http://u:s3cret@h:xx/?token=abc", "http://***", []string{"s3cret", "abc"}},
		{"https://ghp_x@github.com/o/r.git", "https://***", []string{"ghp_x"}},
		{"https://ghp_x@github.com:xx/o/r.git", "https://***", []string{"ghp_x"}},
		{"--url=https://ghp_x@github.com/o/r.git", "--url=https://***", []string{"ghp_x"}},
		{"postgres://u:pa/ss@h/db", "postgres://***", []string{"pa/ss"}},
		{"redis://:p#w@h", "redis://***", []string{"p#w"}},
		{"http://u:1#x@h", "http://***", []string{"1#x"}},
		{`exec app --password "hunter 2"`, "exec app --password ***", []string{"hunter"}},
		{"--password='a b'", "--password=***", []string{"a b"}},
		{`PASS="x y" PORT=80`, "PASS=***", []string{"x y"}},
		{`PASS="x y`, "PASS=***", []string{"x y"}},
		{`exec app --password "hunter 2`, "exec app --password ***", []string{"hunter"}},
		{"grep -q 'ready=' /tmp/x && exec app --password hunter2", "grep -q 'ready=' /tmp/x && exec app --password ***", []string{"hunter2"}},
		{"grep -q 'ready=' /tmp/x && exec app --token=abc", "grep -q 'ready=' /tmp/x && exec app --token=***", []string{"abc"}},
		{"echo a=' ; app --password hunter2", "echo a=' ; app --password ***", []string{"hunter2"}},
		{"echo it's ok; API_TOKEN=abc run", "echo it's ok; API_TOKEN=***", []string{"abc"}},
		{`curl "http://u:pq wz@h/x"`, `curl "http://***`, []string{"pq", "wz"}},
		{`exec app --dsn "postgres://u:pq wz@h/db"`, `exec app --dsn "postgres://***`, []string{"pq", "wz"}},
		{`PASS="sa \" sb" PORT=80`, "PASS=***", []string{"sa", "sb"}},
		{"su app -c 'exec app --password hunter2'", "su app -c 'exec app --password ***", []string{"hunter2"}},
		{`echo "PORT=1 API_TOKEN=abc"`, `echo "PORT=1 API_TOKEN=***`, []string{"abc"}},
		{`x\ --password hunter2`, `x\ --password ***`, []string{"hunter2"}},
		{`bash -c "runuser -u x -- sh -c \"app --token=abc\""`, `bash -c "runuser -u x -- sh -c \"app --token=***`, []string{"abc"}},
		{"app '--password' hunter2", "app '--password' ***", []string{"hunter2"}},
		{`app "--password" hunter2`, `app "--password" ***`, []string{"hunter2"}},
		{"it's PASS=abc 'API_KEY=def", "it's PASS=***", []string{"abc", "def"}},
		{`runuser -u x -- sh -c "app --token=abc --db=x"`, `runuser -u x -- sh -c "app --token=***`, []string{"abc"}},
		{`curl -u "user:pw1" http://h`, "curl -u ***", []string{"pw1"}},
		{"curl -u user:pw1 http://h", "curl -u ***", []string{"pw1"}},
		{"curl --user=user:pw1 http://h", "curl --user=***", []string{"pw1"}},
		{`curl --user="user:p w" http://h`, "curl --user=***", []string{"p w"}},
		{`curl -H "Authorization: Bearer tkn" http://h`, `curl -H "Authorization:***`, []string{"tkn"}},
		{`curl -H 'proxy-authorization: Basic dXA6cA==' http://h`, `curl -H 'proxy-authorization:***`, []string{"dXA6cA=="}},
		{`sh -c "curl -H 'Authorization: Bearer tkn' u"`, `sh -c "curl -H 'Authorization:***`, []string{"tkn"}},
		{`"Authorization: tkn"`, `"Authorization:***`, []string{"tkn"}},
		{`echo "Authorization tkn"`, `echo "Authorization***`, []string{"tkn"}},
		{`su app -c 'app --dsn "postgres://u:pq wz@h/db" --password hunter2'`, `su app -c 'app --dsn "postgres://***`, []string{"pq", "wz", "hunter2"}},
		{`echo "http://h/x --password hunter2"`, `echo "http://h/x --password ***`, []string{"hunter2"}},
		{`X="http://h/ --password hunter2"`, `X="http://h/ --password ***`, []string{"hunter2"}},
		{`su app -c 'curl -u user:pw1 -H "Authorization: Bearer tkn" http://h'`, "su app -c 'curl -u ***", []string{"pw1", "tkn"}},
		{`'"PASS=x y"'`, `'"PASS=***`, []string{"x y", " y"}},
		{`--password="a"'b c'`, "--password=***", []string{"b c", "c'"}},
		{`--password "a"'b c' next`, "--password ***", []string{"b c", "c'"}},
		{`a="--password hunter2"`, `a="--password ***`, []string{"hunter2"}},
		{`curl -H Authorization:\ Bearer\ tkn`, "curl -H Authorization:***", []string{"tkn"}},
		{`-H "X-Api-Key: kkk"`, `-H "X-Api-Key:***`, []string{"kkk"}},
		{"npm config set //registry.npmjs.org/:_authToken=tkn", "npm config set //registry.npmjs.org/:_authToken=***", []string{"tkn"}},
		{"-auth-key=k1", "-auth-key=***", []string{"k1"}},
		// U24: packed short password flags of known tools.
		{"mysql -uroot -phunter2 db", "mysql -uroot -p***", []string{"hunter2"}},
		{"/usr/bin/mysqldump -h db -p'hun ter2' x", "/usr/bin/mysqldump -h db -p***", []string{"hun", "ter2"}},
		{"sh -c 'mariadb-dump -pHUNTER2'", "sh -c 'mariadb-dump -p***", []string{"HUNTER2"}},
		{"redis-cli -h h -a hunter2 ping", "redis-cli -h h -a ***", []string{"hunter2"}},
		{"valkey-cli -ahunter2", "valkey-cli -a***", []string{"hunter2"}},
		{"redis-cli --pass hunter2", "redis-cli --pass ***", []string{"hunter2"}},
		// U24: cookie headers like authorization.
		{`curl -H "Cookie: sid=abc"`, `curl -H "Cookie:***`, []string{"abc"}},
		{`curl -H 'set-cookie: sid=abc'`, `curl -H 'set-cookie:***`, []string{"abc"}},
		{"curl -HCookie:sid=abc", "curl -HCookie:***", []string{"abc"}},
		// U24: punctuation around a secret flag.
		{"app --password;hunter2", "app --password;***", []string{"hunter2"}},
		{"app --password,hunter2", "app --password,***", []string{"hunter2"}},
		{"(--password hunter2)", "(--password ***", []string{"hunter2"}},
		{"[--token tkn]", "[--token ***", []string{"tkn"}},
		{`"--password=hunter2"`, `"--password=***`, []string{"hunter2"}},
		{`'--password' hunter2`, `'--password' ***`, []string{"hunter2"}},
		// U24: -u with a quoted user:password holding a blank.
		{`curl -u "us er:pw1" http://h`, "curl -u ***", []string{"pw1"}},
		{`curl --user='us er:pw1' http://h`, "curl --user=***", []string{"pw1"}},
		// Accepted over-masks.
		{"curl --cookie-jar /tmp/j", "curl --cookie***", nil},
		{"docker run -u 1000:1000", "docker run -u ***", nil},
		{"https://h/users/@me", "https://***", nil},
		{"curl http://localhost:4873/@myorg/pkg", "curl http://***", nil},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got := displayArgv([]string{tc.in})
			if got != tc.want {
				t.Errorf("displayArgv(%q) = %q, want %q", tc.in, got, tc.want)
			}
			assertNoSecret(t, model.FieldChange{Field: "command", New: got}, tc.secrets...)
		})
	}
}

// TestRedactArgvTokenKeepsPlain: tokens with no marker come back byte-for-byte.
func TestRedactArgvTokenKeepsPlain(t *testing.T) {
	for _, in := range []string{
		"", `echo  "a b"   'c'`, "--port=8080", "http://h:8080/x?a=1&b=two",
		`NAME="a b" PORT=80`, "nginx -g 'daemon off;'", `printf '%s\n' "x"`,
		`java -Dx="a b" -jar app.jar`, `sh -c "a | b && c"`, `echo "a b" && run`,
		`run \`, `echo "a'b" 'a"b'`, "echo it's x=1 '...", "git@github.com:o/r.git",
		"mail a@b.com", "npm i @scope/pkg", "https://registry.npmjs.org/scope/pkg",
		"--db-password", "--user", "python -u app.py", "python3 -u -m http.server",
		"sort -u f", "runuser -u app", "--user=app",
		"mysql -P 3306 -h db", "mysql -p db", "redis-cli -h host", "psql -p 5432",
		"python -u app.py -p 1", `runuser -u "a b" x`,
	} {
		want := map[string]nextMask{"--db-password": maskAll, "--user": maskIfColon, "runuser -u app": maskNone}[in]
		if got, next := redactArgvToken(in); got != in || next != want {
			t.Errorf("redactArgvToken(%q) = %q, %v; want it unchanged", in, got, next)
		}
	}
}

// TestDisplayArgvCrossToken: a secret flag or -u/--user ending a token masks
// the whole next token.
func TestDisplayArgvCrossToken(t *testing.T) {
	cases := []struct {
		argv    []string
		want    string
		secrets []string
	}{
		{[]string{"app", "--password", "hunter2 extra"}, "app --password ***", []string{"hunter2", "extra"}},
		{[]string{"app", "--password", `"x y"`}, "app --password ***", []string{"x y"}},
		{[]string{"curl", "-u", "user:pw1", "http://h"}, "curl -u *** http://h", []string{"pw1"}},
		{[]string{"curl", "--user", `"user:p w"`}, "curl --user ***", []string{"p w"}},
		{[]string{"curl", "-H", "Authorization: Bearer tkn"}, "curl -H Authorization:***", []string{"tkn"}},
		{[]string{"sh", "-c", "exec app --password", "hunter2"}, "sh -c exec app --password ***", []string{"hunter2"}},
		{[]string{"sh", "-c", "su app -c 'exec app --password hunter2'"}, "sh -c su app -c 'exec app --password ***", []string{"hunter2"}},
		// The token's end decides on its own, apart from earlier cuts.
		{[]string{"sh", "-c", "app --password ", "hunter2"}, "sh -c app --password *** ***", []string{"hunter2"}},
		{[]string{"app", "--password\t", "hunter2"}, "app --password\t*** ***", []string{"hunter2"}},
		{[]string{"sh", "-c", "curl http://u@h --password", "hunter2"}, "sh -c curl http://*** ***", []string{"hunter2"}},
		{[]string{"--password=", "x"}, "--password=*** ***", []string{"x"}},
		{[]string{"app", "DB_PASS=", "x"}, "app DB_PASS=*** ***", []string{"x"}},
		// -u/--user masks only a user:password value.
		{[]string{"python", "-u", "app.py"}, "python -u app.py", nil},
		{[]string{"python3", "-u", "-m", "http.server"}, "python3 -u -m http.server", nil},
		{[]string{"sort", "-u", "f"}, "sort -u f", nil},
		{[]string{"runuser", "-u", "app", "--", "run"}, "runuser -u app -- run", nil},
		// U24: tool context from argv[0], also across items.
		{[]string{"mysql", "-uroot", "-phunter2"}, "mysql -uroot -p***", []string{"hunter2"}},
		{[]string{"/usr/local/bin/redis-cli", "-a", "hunter2", "ping"}, "/usr/local/bin/redis-cli -a *** ping", []string{"hunter2"}},
		{[]string{"redis-cli", "-h", "host", "-a"}, "redis-cli -h host -a", nil},
		{[]string{"mysql", "-P", "3306", "-p", "db"}, "mysql -P 3306 -p db", nil},
		{[]string{"redis-cli", "-h", "host", "ping"}, "redis-cli -h host ping", nil},
		{[]string{"python", "-a", "x", "-px"}, "python -a x -px", nil},
		{[]string{"curl", "-H", "Cookie:", "sid=abc"}, "curl -H Cookie:*** ***", []string{"abc"}},
		{[]string{"curl", "--cookie", "sid=abc"}, "curl --cookie*** ***", []string{"abc"}},
		{[]string{"app", "(--password", "hunter2)"}, "app (--password ***", []string{"hunter2"}},
		{[]string{"app", "--password;", "hunter2"}, "app --password;*** ***", []string{"hunter2"}},
		{[]string{"curl", "-u", `"us`, `er:pw1"`, "http://h"}, "curl -u *** *** http://h", []string{"pw1"}},
		{[]string{"curl", "-u", `'a`, `b`, `c:pw1'`, "x"}, "curl -u *** *** *** x", []string{"pw1"}},
		// Review 1 D1: an auth scheme split across items.
		{[]string{"curl", "-H", "Authorization:", "Bearer", "TKN1"}, "curl -H Authorization:*** *** ***", []string{"TKN1"}},
		{[]string{"curl", "-H", "authorization:", "bearer", "TKN1", "u"}, "curl -H authorization:*** *** *** u", []string{"TKN1"}},
		{[]string{"curl", "-H", "Proxy-Authorization:", "Basic", "TKN1"}, "curl -H Proxy-Authorization:*** *** ***", []string{"TKN1"}},
		{[]string{"curl", "-H", "Authorization:", "Token", "TKN1"}, "curl -H Authorization:*** *** ***", []string{"TKN1"}},
		{[]string{"curl", "-H", "Authorization:", "Digest", "TKN1"}, "curl -H Authorization:*** *** ***", []string{"TKN1"}},
		{[]string{"curl", "-H", "Cookie:", "SID1", "u"}, "curl -H Cookie:*** *** u", []string{"SID1"}},
		{[]string{"curl", "-H", "Set-Cookie:", `"Bearer"`, "TKN1"}, "curl -H Set-Cookie:*** *** ***", []string{"TKN1"}},
		{[]string{"curl", "-H", `"Authorization:`, "Bearer", `TKN1"`}, `curl -H "Authorization:*** *** ***`, []string{"TKN1"}},
		{[]string{"curl", "-H", "Authorization: Bearer", "TKN1"}, "curl -H Authorization:*** ***", []string{"TKN1"}},
		{[]string{"curl", "-H", "Authorization:Bearer", "TKN1"}, "curl -H Authorization:*** ***", []string{"TKN1"}},
		{[]string{"curl", "-H", "Authorization", ":", "Bearer", "TKN1"}, "curl -H Authorization*** *** *** ***", []string{"TKN1"}},
		{[]string{"echo", "Bearer", "x"}, "echo Bearer x", nil},
		// Review 1 D2: a tool after a shell separator.
		{[]string{"sh", "-c", "true;mysql -pTKN1"}, "sh -c true;mysql -p***", []string{"TKN1"}},
		{[]string{"sh", "-c", "true&&mysql -pTKN1"}, "sh -c true&&mysql -p***", []string{"TKN1"}},
		{[]string{"sh", "-c", "a|mysql -pTKN1"}, "sh -c a|mysql -p***", []string{"TKN1"}},
		{[]string{"sh", "-c", "`mysql -pTKN1`"}, "sh -c `mysql -p***", []string{"TKN1"}},
		{[]string{"sh", "-c", "$(mysql -pTKN1)"}, "sh -c $(mysql -p***", []string{"TKN1"}},
		{[]string{"sh", "-c", "true;redis-cli -aTKN1"}, "sh -c true;redis-cli -a***", []string{"TKN1"}},
		{[]string{"sh", "-c", "a|redis-cli -a TKN1"}, "sh -c a|redis-cli -a ***", []string{"TKN1"}},
		{[]string{"sh", "-c", "true;mysql -P 3306 -p db; redis-cli -h host"}, "sh -c true;mysql -P 3306 -p db; redis-cli -h host", nil},
		{[]string{"runuser", "-u", `"a`, `b"`, "x"}, `runuser -u "a b" x`, nil},
		{[]string{"sh", "-c", strings.Repeat("a", 5) + `="x"`}, `sh -c aaaaa="x"`, nil},
	}
	for _, tc := range cases {
		got := displayArgv(tc.argv)
		if got != tc.want {
			t.Errorf("displayArgv(%q) = %q, want %q", tc.argv, got, tc.want)
		}
		assertNoSecret(t, model.FieldChange{Field: "command", New: got}, tc.secrets...)
	}
}

// TestRedactArgvLinear: adversarial tokens scale linearly with their size. A
// wall-clock budget flakes on a loaded host, so each input is timed at n and
// 16n and the ratio is checked: linear work grows about 16x, quadratic about
// 256x, and the limit of 64 sits between them. Skipped under the race
// detector, whose uneven slowdown says nothing about complexity.
func TestRedactArgvLinear(t *testing.T) {
	if raceEnabled {
		t.Skip("timing is not a complexity measure under -race")
	}
	if testing.Short() {
		// Wall-clock ratios fail on a loaded machine (parallel builds); the
		// full run (make gate) keeps the guard.
		t.Skip("timing test: runs without -short")
	}
	const n = 16 << 10
	gens := map[string]func(size int) string{
		"a then =\"x\"": func(size int) string {
			return strings.Repeat("a", size/5) + strings.Repeat(`="x"`, size/5)
		},
	}
	for _, unit := range []string{`a='`, `"`, `'`, `\`, "@", "http://u:p@", `x' "y`, `PASS="`, "://", "a", "-", "pass", " -", "a-", "--user=", "-u ", "-u a:", "x --password", "-u \"", "mysql -p", "redis-cli -a ", "(--password;", "cookie:", "Authorization: ", "Authorization: Bearer ", ": ", ";mysql -p"} {
		gens[unit] = func(size int) string { return strings.Repeat(unit, size/len(unit)) }
	}
	// Each run starts from a collected heap, and the best of five drops
	// scheduler and GC noise.
	timeIt := func(in string) time.Duration {
		best := time.Duration(math.MaxInt64)
		for range 5 {
			runtime.GC()
			start := time.Now()
			displayArgv([]string{in, in})
			displayArgv(strings.Split(in, " "))
			best = min(best, time.Since(start))
		}
		return best
	}
	for name, gen := range gens {
		// A loaded machine (parallel packages, builds) stretches single runs
		// either way. Noise only adds time, so the best of each size over the
		// attempts is the clean measurement; quadratic work stays 256x however
		// clean, so a best ratio still at 64x after five attempts is the defect.
		small, big := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
		for range 5 {
			small, big = min(small, timeIt(gen(n))), min(big, timeIt(gen(16*n)))
			if big < 64*small {
				break
			}
		}
		if big >= 64*small {
			t.Errorf("displayArgv(%q): %v at %d bytes, %v at %d bytes; want about 16x (linear), not 256x", name, small, n, big, 16*n)
		}
	}
}

// TestArgvChangeU24Shapes: the diff's command change masks the U24 shapes,
// and a change only in such a secret still shows.
func TestArgvChangeU24Shapes(t *testing.T) {
	if ch := argvChange("command", []string{"curl", "-H", "Authorization:", "Basic", "OLD3"}, nil); ch.Old != "curl -H Authorization:*** *** ***" {
		t.Errorf("scheme old = %q", ch.Old)
	}
	ch := argvChange("command",
		[]string{"mysql", "-pOLD1", "-H", "Cookie: OLD2"},
		[]string{"mysql", "-pNEW1", "-H", "Cookie: OLD2"})
	assertNoSecret(t, ch, "OLD1", "NEW1", "OLD2")
	if ch.New != "mysql -p*** -H Cookie:*** (secret changed)" {
		t.Errorf("new = %q", ch.New)
	}
}
