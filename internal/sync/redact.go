package sync

import "strings"

// secretWords are the name parts that usually carry a credential.
var secretWords = []string{"pass", "secret", "token", "key", "pwd", "credential", "auth"}

// displayArgv joins argv for display with credentials masked. Each token is
// cut at its earliest credential marker (see redactArgvToken) and everything
// after the cut becomes "***". A secret flag or a secret-named NAME= that ends
// a token masks the whole next token; -u/--user ending a token masks it only
// when it holds a ':' (user:password). Tokens with no marker are kept
// byte-for-byte. The trade-off is by design: no shell parsing, so nested
// quoting cannot hide a secret, at the cost of over-masking the rest of the
// argument. Drift is still decided on the raw argv.
func displayArgv(argv []string) string {
	return strings.Join(RedactArgv(argv), " ")
}

// RedactArgv is displayArgv kept as a list: each item cut at its credential
// marker, and an item a secret flag (or -u/--user) points at masked whole.
// After -u/--user, an item opening a quote it does not close masks through
// the item closing it when that span holds a ':'.
func RedactArgv(argv []string) []string {
	if argv == nil {
		return nil
	}
	out := make([]string, 0, len(argv))
	next := maskNone
	var tools argvTools
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		if next == maskIfColon {
			if end, colon := quotedSpan(argv, i); colon {
				for ; i <= end; i++ {
					tools = toolsIn(argv[i], tools)
					out = append(out, maskedValue)
				}
				i = end
				next = maskNone
				continue
			}
		}
		if next == maskAll || next == maskScheme {
			tools = toolsIn(tok, tools)
			out = append(out, maskedValue)
			next = afterMasked(tok, next)
			continue
		}
		var masked string
		masked, next, tools = redactArgvTokenIn(tok, tools)
		out = append(out, masked)
	}
	return out
}

// quotedSpan looks at toks[i] for a -u/--user value: end is the item that
// closes the quote toks[i] opens (toks[i] itself when it opens none or
// closes it, the last item when none does), and colon reports a ':' in
// toks[i..end].
func quotedSpan(toks []string, i int) (end int, colon bool) {
	tok := toks[i]
	colon = strings.Contains(tok, ":")
	if tok == "" || tok[0] != '"' && tok[0] != '\'' || strings.IndexByte(tok[1:], tok[0]) >= 0 {
		return i, colon
	}
	q := tok[0]
	for end = i + 1; end < len(toks); end++ {
		colon = colon || strings.Contains(toks[end], ":")
		if strings.IndexByte(toks[end], q) >= 0 {
			return end, colon
		}
	}
	return len(toks) - 1, colon
}

// nextMask says how a token's end affects the next argv token.
type nextMask int

const (
	maskNone    nextMask = iota
	maskAll              // a secret flag or secret NAME= ends the token
	maskIfColon          // -u/--user ends the token: mask a user:password
	maskScheme           // a header marker ends the token: mask the next, and after a scheme word the one after
)

// schemeWords are HTTP auth schemes whose credential follows as a word.
var schemeWords = []string{"bearer", "basic", "token", "digest"}

func isSchemeWord(lowerRun string) bool {
	for _, w := range schemeWords {
		if lowerRun == w {
			return true
		}
	}
	return false
}

// afterMasked is the state for the item after tok, which was masked whole
// under next: after a header marker, a scheme word masks one more item and
// a lone ':' or '=' keeps the header state.
func afterMasked(tok string, next nextMask) nextMask {
	if next != maskScheme {
		return maskNone
	}
	w := asciiLower(strings.Trim(tok, " \t\r\n\v\f\"'"))
	switch {
	case isSchemeWord(w):
		return maskAll
	case w == ":" || w == "=":
		return maskScheme
	}
	return maskNone
}

// redactArgvToken cuts one token at its earliest credential marker: the text
// up to the cut is kept and the rest becomes "***". next reports what the
// token's end means for the next token (see tokenEnd), apart from the cut.
func redactArgvToken(tok string) (masked string, next nextMask) {
	masked, next, _ = redactArgvTokenIn(tok, 0)
	return masked, next
}

// redactArgvTokenIn is redactArgvToken inside an argv whose earlier tokens
// named the tools in tools; it returns those plus the ones tok names.
func redactArgvTokenIn(tok string, tools argvTools) (string, nextMask, argvTools) {
	tools = toolsIn(tok, tools)
	next := tokenEnd(tok, tools)
	if cut := argvCut(tok, tools); cut >= 0 {
		return tok[:cut] + "***", next, tools
	}
	return tok, next, tools
}

// argvTools is a set of packedTools bits.
type argvTools uint8

// packedTools are the tools whose short flag takes a password: packed
// (-pVALUE) always, and as the next word too when spaced is set. mysql's -P
// is a port and its "-p VALUE" prompts (VALUE is the database), so both stay
// visible; no known tool uses -P for a password.
var packedTools = map[string]struct {
	bit    argvTools
	flag   byte
	spaced bool
}{
	"mysql":        {1, 'p', false},
	"mariadb":      {1, 'p', false},
	"mysqldump":    {1, 'p', false},
	"mysqladmin":   {1, 'p', false},
	"mariadb-dump": {1, 'p', false},
	"redis-cli":    {2, 'a', true},
	"valkey-cli":   {2, 'a', true},
}

// toolsIn adds the packedTools named by a word of tok (also a path's last
// part, /usr/bin/mysql) to tools. Over-masking: a tool named anywhere earlier
// in the argv or the token counts for the whole token.
func toolsIn(tok string, tools argvTools) argvTools {
	for start := 0; start < len(tok); {
		if !isNameChar(tok[start]) {
			start++
			continue
		}
		end := start
		for end < len(tok) && isNameChar(tok[end]) {
			end++
		}
		// Any non-name byte bounds a tool name (;mysql, |mysql, `mysql).
		if t, ok := packedTools[asciiLower(tok[start:end])]; ok {
			tools |= t.bit
		}
		start = end
	}
	return tools
}

// packedCut is the cut for a short password flag of a tool in tools at
// tok[start:end], or -1: after the flag letter when a value is packed on,
// or after the blank for a spaced flag.
func packedCut(tok string, start, end int, tools argvTools) int {
	if end-start < 2 || tok[start] != '-' || tok[start+1] == '-' {
		return -1
	}
	for _, t := range packedTools {
		if tools&t.bit == 0 || tok[start+1] != t.flag {
			continue
		}
		if start+2 < len(tok) && !isBlank(tok[start+2]) {
			return start + 2
		}
		if t.spaced && start+2 < len(tok) {
			return start + 3
		}
	}
	return -1
}

// isSpacedFlag reports a spaced password flag (redis-cli -a) of a tool in
// tools; lowerRun is the whole word.
func isSpacedFlag(lowerRun string, tools argvTools) bool {
	if len(lowerRun) != 2 || lowerRun[0] != '-' {
		return false
	}
	for _, t := range packedTools {
		if tools&t.bit != 0 && t.spaced && lowerRun[1] == t.flag {
			return true
		}
	}
	return false
}

// headerWords are header names whose value is a credential, matched
// anywhere in a token, any case (set-cookie holds cookie).
var headerWords = []string{"authorization", "cookie"}

// endsHeaderWord reports a lowered word ending in a headerWords entry.
func endsHeaderWord(lowerRun string) bool {
	for _, w := range headerWords {
		if strings.HasSuffix(lowerRun, w) {
			return true
		}
	}
	return false
}

// tokenEnd looks at the last word of tok, after trailing blanks, closing
// punctuation (;,)]) and at most one quote: a secret flag, a spaced password
// flag of a tool in tools, a header word, or a secret-named NAME= / Name: /
// --name= gives maskAll, a -u/--user word gives maskIfColon. Earlier cuts in
// tok do not matter.
func tokenEnd(tok string, tools argvTools) nextMask {
	e := trimEndPunct(tok, len(tok))
	if e > 0 && (tok[e-1] == '"' || tok[e-1] == '\'') {
		e--
	}
	e = trimEndPunct(tok, e)
	sep := e > 0 && (tok[e-1] == '=' || tok[e-1] == ':')
	if sep {
		e--
	}
	s := e
	for s > 0 && isNameChar(tok[s-1]) {
		s--
	}
	if s == e {
		return maskNone
	}
	run := asciiLower(tok[s:e])
	if endsHeaderWord(run) {
		return maskScheme
	}
	if !sep && isSchemeWord(run) && afterHeaderMarker(tok, s) {
		return maskAll
	}
	secret := hasSecretWord(run)
	if sep {
		if secret {
			return maskAll
		}
		return maskNone
	}
	if !wordStart(tok, s) {
		return maskNone
	}
	switch {
	case secret && run[0] == '-', isSpacedFlag(run, tools):
		return maskAll
	case run == "-u" || run == "--user":
		return maskIfColon
	}
	return maskNone
}

// afterHeaderMarker reports a header word and ':' or '=' (blanks and quotes
// around it allowed) right before tok[s:].
func afterHeaderMarker(tok string, s int) bool {
	j := s
	for j > 0 && (isBlank(tok[j-1]) || tok[j-1] == '"' || tok[j-1] == '\'') {
		j--
	}
	if j == 0 || tok[j-1] != ':' && tok[j-1] != '=' {
		return false
	}
	j--
	for j > 0 && (isBlank(tok[j-1]) || tok[j-1] == '"' || tok[j-1] == '\'') {
		j--
	}
	k := j
	for k > 0 && isNameChar(tok[k-1]) {
		k--
	}
	return endsHeaderWord(asciiLower(tok[k:j]))
}

// trimEndPunct drops blanks and closing punctuation (;,)]) before e.
func trimEndPunct(tok string, e int) int {
	for e > 0 && (isBlank(tok[e-1]) || isClosePunct(tok[e-1])) {
		e--
	}
	return e
}

func isClosePunct(c byte) bool { return c == ';' || c == ',' || c == ')' || c == ']' }

// wordStart reports a word boundary before tok[start]: the start, a blank, a
// quote, '=' or an opening '(' / '['.
func wordStart(tok string, start int) bool {
	return start == 0 || isBlank(tok[start-1]) || strings.IndexByte(`"'=([`, tok[start-1]) >= 0
}

// argvCut returns the earliest cut in tok, or -1. The markers are:
//   - a secret-named `name=` or `name:`, blanks or quotes allowed before the
//     = or : (NAME=, --name=, X-Api-Key:, ?token=): cut after the = or :;
//   - a secret-named flag word (-x / --x, maybe quoted or after ( or [) and
//     a blank or closing punctuation (;,)]): cut after that;
//   - a short password flag of a tool in tools (packedTools): mysql -pVALUE
//     cuts after -p, redis-cli -aVALUE / -a VALUE after -a or the blank;
//   - "://" with an "@" later in tok: cut after "://";
//   - a -u or --user word and a blank, or --user=, whose value word (or
//     quoted span) holds a ':' (user:password): cut after the blank or =;
//   - a header word (authorization, cookie, set-cookie), any case: cut
//     after its ':' or '=', else after the word.
//
// One pass over name runs, a look at the word after each -u/--user, plus a
// few substring searches: linear time.
func argvCut(tok string, tools argvTools) int {
	lower := asciiLower(tok)
	cut := -1
	if i := strings.Index(tok, "://"); i >= 0 && strings.Contains(tok[i+3:], "@") {
		cut = i + 3
	}
	for _, w := range headerWords {
		if i := strings.Index(lower, w); i >= 0 {
			// Keep a header's ':' (or '=') visible when it follows.
			k := skipBlanksQuotes(tok, i+len(w))
			if k < len(tok) && (tok[k] == ':' || tok[k] == '=') {
				cut = minCut(cut, k+1)
			} else {
				cut = minCut(cut, i+len(w))
			}
		}
	}
	// wordHasColon reports a ':' in the word starting at i, after blanks and
	// up to the next blank, or in the quoted span through its closing quote.
	// It remembers the last word scanned, so repeated -u/--user in one word
	// stay linear.
	wEnd, lastColon := -1, -1
	wordHasColon := func(i int) bool {
		for i < len(tok) && isBlank(tok[i]) {
			i++
		}
		if i >= wEnd {
			wEnd, lastColon = i, -1
			var q byte
			if wEnd < len(tok) && (tok[wEnd] == '"' || tok[wEnd] == '\'') {
				q = tok[wEnd]
				wEnd++
			}
			for ; wEnd < len(tok) && (q != 0 && tok[wEnd] != q || q == 0 && !isBlank(tok[wEnd])); wEnd++ {
				if tok[wEnd] == ':' {
					lastColon = wEnd
				}
			}
		}
		return lastColon >= i
	}
	for start := 0; start < len(tok) && (cut < 0 || start < cut); {
		if !isNameChar(tok[start]) {
			start++
			continue
		}
		end := start
		for end < len(tok) && isNameChar(tok[end]) {
			end++
		}
		run := lower[start:end]
		secret := hasSecretWord(run)
		user := run == "-u" || run == "--user"
		bounded := wordStart(tok, start)
		if bounded && tools != 0 {
			if c := packedCut(tok, start, end, tools); c >= 0 {
				return minCut(cut, c)
			}
		}
		// name= / name: after optional blanks or quotes.
		k := skipBlanksQuotes(tok, end)
		if k < len(tok) && (tok[k] == '=' || tok[k] == ':') && secret {
			return minCut(cut, k+1)
		}
		if run == "--user" && bounded && k == end && k < len(tok) && tok[k] == '=' && wordHasColon(k+1) {
			return minCut(cut, k+1)
		}
		// A flag word: boundary before, optional closing quote, then a blank
		// (or, for a secret flag, closing punctuation).
		if (secret && run[0] == '-' || user) && bounded {
			m := end
			if m < len(tok) && (tok[m] == '"' || tok[m] == '\'') {
				m++
			}
			if m < len(tok) && !user && isClosePunct(tok[m]) {
				return minCut(cut, m+1)
			}
			if m < len(tok) && isBlank(tok[m]) && (!user || wordHasColon(m+1)) {
				return minCut(cut, m+1)
			}
		}
		start = end
	}
	return cut
}

// skipBlanksQuotes returns the first index from i that is not a blank or quote.
func skipBlanksQuotes(tok string, i int) int {
	for i < len(tok) && (isBlank(tok[i]) || tok[i] == '"' || tok[i] == '\'') {
		i++
	}
	return i
}

func minCut(cut, c int) int {
	if cut >= 0 && cut < c {
		return cut
	}
	return c
}

func isNameChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '_' || c == '.' || c == '-'
}

func isBlank(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func hasSecretWord(lowerName string) bool {
	for _, w := range secretWords {
		if strings.Contains(lowerName, w) {
			return true
		}
	}
	return false
}

// asciiLower lowers A-Z only, so byte offsets match the input.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
