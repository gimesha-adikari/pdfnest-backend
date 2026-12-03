package parsers

import (
	"regexp"
	"strings"
)

const (
	maskedCredentials = "<credentials>"
	maskedValue       = "<redacted>"
)

var (
	reURLToken  = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.\-]*://[^\s"'<>` + "`" + `)]+`)
	reURLUser   = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.\-]*://)[^/?#]*@`)
	reQueryPair = regexp.MustCompile(`([?&;])([^=&#;\s]+)=([^&#;\s]*)`)
	reCamel     = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	reNonAlnum  = regexp.MustCompile(`[^A-Za-z0-9]+`)
)

// MaskSensitiveText hides credentials inside URL-shaped substrings of s: the user:password@
// part becomes <credentials> and query parameters with secret-looking names lose their value.
// Scheme, host, path and harmless parameters are kept. Text without URLs is returned unchanged.
func MaskSensitiveText(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	return reURLToken.ReplaceAllStringFunc(s, maskURL)
}

func maskURL(u string) string {
	u = reURLUser.ReplaceAllString(u, "${1}"+maskedCredentials+"@")
	return reQueryPair.ReplaceAllStringFunc(u, func(pair string) string {
		m := reQueryPair.FindStringSubmatch(pair)
		if len(m) == 4 && isSecretQueryName(m[2]) {
			return m[1] + m[2] + "=" + maskedValue
		}
		return pair
	})
}

// nameWords splits an identifier on underscores, dashes, dots and camelCase boundaries.
func nameWords(name string) []string {
	spaced := reCamel.ReplaceAllString(name, "${1}_${2}")
	parts := reNonAlnum.Split(strings.ToUpper(spaced), -1)
	words := parts[:0]
	for _, p := range parts {
		if p != "" {
			words = append(words, p)
		}
	}
	return words
}

var secretQueryWords = map[string]bool{
	"TOKEN": true, "KEY": true, "SECRET": true, "PASSWORD": true, "PASSWD": true, "PWD": true,
	"SIG": true, "SIGNATURE": true, "AUTH": true, "APIKEY": true, "CREDENTIAL": true, "CREDENTIALS": true,
}

func isSecretQueryName(name string) bool {
	for _, w := range nameWords(name) {
		if secretQueryWords[w] {
			return true
		}
	}
	return false
}

var secretEnvWords = map[string]bool{
	"SECRET": true, "SECRETS": true, "PASSWORD": true, "PASSWD": true, "PWD": true, "PASSPHRASE": true,
	"TOKEN": true, "CREDENTIAL": true, "CREDENTIALS": true, "APIKEY": true, "PRIVATEKEY": true,
}

// secretEnvPairs are two-word combinations that mark a secret ("API" + "KEY").
var secretEnvPairs = map[string]bool{
	"API KEY": true, "ACCESS KEY": true, "SECRET KEY": true, "PRIVATE KEY": true,
	"SIGNING KEY": true, "ENCRYPTION KEY": true, "CLIENT SECRET": true, "AUTH TOKEN": true,
}

// harmlessEnvSuffixes are trailing words showing that the variable holds a setting about a
// secret (a lifetime, a file path, a name), not the secret itself.
var harmlessEnvSuffixes = map[string]bool{
	"TTL": true, "EXPIRY": true, "EXPIRES": true, "EXPIRATION": true, "TIMEOUT": true, "SECONDS": true,
	"MINUTES": true, "HOURS": true, "DAYS": true, "LIFETIME": true, "URL": true, "URI": true,
	"PREFIX": true, "NAME": true, "PATH": true, "FILE": true, "HEADER": true, "LENGTH": true,
	"SIZE": true, "COUNT": true, "LIMIT": true, "ENABLED": true, "ID": true,
}

// isSecretEnvName classifies a variable name as secret by whole words, never by substring:
// MAX_OUTPUT_TOKENS, a bare KEY, AUTH_URL and KEY_PREFIX are not secrets.
func isSecretEnvName(name string) bool {
	words := nameWords(name)
	if len(words) == 0 {
		return false
	}
	if harmlessEnvSuffixes[words[len(words)-1]] && len(words) > 1 {
		return false
	}
	for i, w := range words {
		if secretEnvWords[w] {
			// TOKENS-style plurals other than SECRETS are not listed, so they never match.
			return true
		}
		if i+1 < len(words) && secretEnvPairs[w+" "+words[i+1]] {
			return true
		}
	}
	return false
}

// IsSecretEnvName reports whether a variable name classifies as secret (whole-word rules).
func IsSecretEnvName(name string) bool { return isSecretEnvName(name) }
