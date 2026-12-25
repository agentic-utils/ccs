package decisions

import (
	"regexp"
	"strings"
)

// A question's text can hold a secret someone pasted, and the record is kept
// for good, so every text goes through Redact on its way in (Decision.clean,
// the one way into the store). It knows secrets by their shape: one that
// looks like an ordinary word gets through.

// Removed stands where a secret was.
const Removed = "[secret removed]"

var (
	// Tokens whose own prefix or form says what they are.
	knownSecret = regexp.MustCompile(strings.Join([]string{
		`\bsk-[A-Za-z0-9_-]{16,}`,                                        // OpenAI, Anthropic
		`\b[sr]k_(?:live|test)_[A-Za-z0-9]{10,}`,                         // Stripe
		`\bwhsec_[A-Za-z0-9+/=]{16,}`,                                    //
		`\bgh[pousr]_[A-Za-z0-9]{20,}`,                                   // GitHub
		`\bgithub_pat_[A-Za-z0-9_]{20,}`,                                 //
		`\bglpat-[A-Za-z0-9_-]{16,}`,                                     // GitLab
		`\bxox[a-z]-[A-Za-z0-9-]{10,}`,                                   // Slack
		`\bxapp-[A-Za-z0-9-]{10,}`,                                       //
		`hooks\.slack\.com/services/[A-Za-z0-9/_-]+`,                     //
		`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`,                                  // AWS
		`\bGOOG1[0-9A-Z]{20,}`,                                           // Google storage HMAC
		`\bAIza[A-Za-z0-9_-]{30,}`,                                       // Google
		`\bya29\.[A-Za-z0-9_-]{20,}`,                                     //
		`\bGOCSPX-[A-Za-z0-9_-]{20,}`,                                    //
		`\blin_(?:api|oauth)_[A-Za-z0-9]{16,}`,                           // Linear
		`\bntn_[A-Za-z0-9]{20,}`,                                         // Notion
		`\bnpm_[A-Za-z0-9]{30,}`,                                         //
		`\bpypi-[A-Za-z0-9_-]{30,}`,                                      //
		`\bhf_[A-Za-z0-9]{20,}`,                                          //
		`\bdop_v1_[a-f0-9]{32,}`,                                         //
		`\bops_eyJ[A-Za-z0-9_-]{20,}`,                                    // 1Password
		`\bdbt[a-z]_[A-Za-z0-9_=-]{20,}`,                                 //
		`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]*)?`, // JWT
	}, "|"))
	pemSecret = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`)
	// scheme://user:password@host
	urlSecret = regexp.MustCompile(`(://[^/\s:@]*:)([^/\s@]+)(@)`)
	// Authorization: Bearer abc, Basic abc
	bearerSecret = regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)([A-Za-z0-9._~+/=-]{16,})`)
	// password = abc, "token": "abc", ?api_key=abc
	assignSecret = regexp.MustCompile(`(?i)((?:password|passwd|passphrase|secret|token|credential|api[_-]?key|access[_-]?key|private[_-]?key|client[_-]?secret)s?["'` + "`" + `]?\s*(?:=|:|\bis\b)\s*["'` + "`" + `]?)([^\s"'` + "`" + `,;&)]{6,})`)
	// Long runs that may be random.
	longRun = regexp.MustCompile(`[A-Za-z0-9+/_=-]{20,}`)
	// Claude's ids for a routine, session, message or tool call open nothing.
	ownID  = regexp.MustCompile(`^(?:trig|session|msg|toolu)_[A-Za-z0-9]+$`)
	webURL = regexp.MustCompile(`https?://[^\s?#"'<>)]+`)
)

// Redact is s with what looks like a secret replaced by Removed.
func Redact(s string) string {
	if s == "" {
		return s
	}
	s = pemSecret.ReplaceAllString(s, Removed)
	s = knownSecret.ReplaceAllString(s, Removed)
	s = urlSecret.ReplaceAllString(s, "${1}"+Removed+"${3}")
	s = replaceValue(bearerSecret, s, func(v string) bool { return mixed(v) })
	s = replaceValue(assignSecret, s, secretValue)
	return redactRandom(s)
}

// replaceValue replaces rx's second group with Removed where bad says so.
func replaceValue(rx *regexp.Regexp, s string, bad func(string) bool) string {
	return rx.ReplaceAllStringFunc(s, func(m string) string {
		g := rx.FindStringSubmatch(m)
		if !bad(g[2]) {
			return m
		}
		return g[1] + Removed
	})
}

// secretValue: what follows "password =" is a value, not a word about one
// or a reference to where one is kept.
func secretValue(v string) bool {
	for _, p := range []string{"$", "<", "{", "op://", "projects/", "http://", "https://", "/", "~", "[", "(", "*", "..."} {
		if strings.HasPrefix(v, p) {
			return false
		}
	}
	return mixed(v)
}

// mixed: v has digits beside letters, or a symbol a word wouldn't.
func mixed(v string) bool {
	digits, letters := 0, 0
	for _, r := range strings.TrimRight(v, ".:!?") {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
			letters++
		case strings.ContainsRune("!@#$%^&*", r):
			return true
		}
	}
	return digits > 0 && letters > 0
}

// redactRandom replaces long runs that look random. A path in a web address
// is left alone (a document's id is one, and it opens nothing by itself);
// its query isn't.
func redactRandom(s string) string {
	var out strings.Builder
	at := 0
	for _, u := range webURL.FindAllStringIndex(s, -1) {
		out.WriteString(longRun.ReplaceAllStringFunc(s[at:u[0]], ifRandom))
		out.WriteString(s[u[0]:u[1]])
		at = u[1]
	}
	out.WriteString(longRun.ReplaceAllStringFunc(s[at:], ifRandom))
	return out.String()
}

func ifRandom(run string) string {
	if ownID.MatchString(run) {
		return run
	}
	for _, part := range strings.FieldsFunc(run, func(r rune) bool { return r == '/' || r == '-' || r == '_' || r == '=' || r == '+' }) {
		if random(part) {
			return Removed
		}
	}
	return run
}

// random: 20 or more letters and digits that keep changing between lower
// case, upper case and digits, as no name or path does. A commit hash or
// UUID has no upper case, so it stays.
func random(s string) bool {
	if len(s) < 20 {
		return false
	}
	class := func(c byte) int {
		switch {
		case c >= '0' && c <= '9':
			return 0
		case c >= 'a' && c <= 'z':
			return 1
		}
		return 2
	}
	var n [3]int
	digitTurns := 0 // changes to or from a digit
	for i := range len(s) {
		c := class(s[i])
		n[c]++
		if i > 0 {
			if p := class(s[i-1]); p != c && (p == 0 || c == 0) {
				digitTurns++
			}
		}
	}
	return n[0] >= 2 && n[1] >= 3 && n[2] >= 3 && digitTurns >= 4
}
