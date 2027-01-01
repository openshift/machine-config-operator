package logext

import (
	"regexp"
	"strings"
)

// urlSchemeRegexp matches a URL scheme anchor ("http://", "https://", …). We
// locate these positions in code rather than matching whole URLs with a single
// pattern because Go's RE2 regexp engine has no lookahead, which we would
// otherwise need to stop one URL token at the start of the next.
var urlSchemeRegexp = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://`)

// pemBlockRegexp matches a complete PEM block (certificate, private key,
// certificate request, …) from its BEGIN delimiter to the matching END
// delimiter. The non-greedy match keeps adjacent blocks independent and the
// label is captured so the redacted output can show what kind of block was
// removed. Only complete blocks are matched: a BEGIN delimiter without its
// END (e.g. a block truncated by log rotation) is left untouched.
var pemBlockRegexp = regexp.MustCompile(`(?s)-----(BEGIN [A-Z0-9 ]+)-----.*?-----(END [A-Z0-9 ]+)-----`)

// base64PEMRegexp matches base64-encoded PEM blocks. "LS0tLS1CRUdJTi" is the
// base64 encoding of "-----BEGIN" — the start of every PEM block. The rest of
// the encoded block (header, body and -----END marker) is consumed as a run of
// base64 characters, including newlines to handle line-wrapped encodings.
var base64PEMRegexp = regexp.MustCompile(`LS0tLS1CRUdJTi[A-Za-z0-9+/=\n]+`)

// SanitizeURLCredentials redacts userinfo in literal URLs embedded in text.
// It preserves the scheme, host, and text outside the userinfo.
//
// For each scheme anchor the authority is the text up to the first '/', '?',
// '#', quote or whitespace, bounded by the start of the next URL so that
// adjacent URLs (e.g. "http://a@x,http://b@y") are handled independently.
// Everything up to and including the last '@' in the authority is the userinfo
// and is replaced with "<redacted>". Redacting the whole userinfo span avoids
// having to reason about its internal structure (empty usernames, passwords
// containing '@' or apostrophes, percent-encoded values, etc.).
func SanitizeURLCredentials(s string) string {
	schemes := urlSchemeRegexp.FindAllStringIndex(s, -1)
	if len(schemes) == 0 {
		return s
	}

	var result strings.Builder
	result.Grow(len(s))
	pos := 0

	for i, scheme := range schemes {
		authorityStart := scheme[1]
		limit := len(s)
		if i+1 < len(schemes) {
			limit = schemes[i+1][0]
		}

		end := limit
		if n := strings.IndexAny(s[authorityStart:limit], "/?#\" \t\r\n"); n >= 0 {
			end = authorityStart + n
		}

		result.WriteString(s[pos:authorityStart])
		authority := s[authorityStart:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			result.WriteString("<redacted>@")
			result.WriteString(authority[at+1:])
		} else {
			result.WriteString(authority)
		}
		pos = end
	}

	result.WriteString(s[pos:])
	return result.String()
}

// SanitizePEMBlocks redacts PEM blocks (certificates, private keys,
// certificate requests, …) embedded in text. The block body is replaced with
// "<redacted>" while the delimiters and label are preserved, so readers can
// still tell that a block was there and of which kind.
func SanitizePEMBlocks(s string) string {
	return pemBlockRegexp.ReplaceAllString(s, "-----$1-----\n<redacted>\n-----$2-----")
}

// SanitizeBase64PEM redacts base64-encoded PEM blocks embedded in text.
// These appear in Ignition configs and ControllerConfig fields where the
// PEM content is base64-encoded without line breaks or delimiters.
func SanitizeBase64PEM(s string) string {
	return base64PEMRegexp.ReplaceAllString(s, "<redacted base64 cert>")
}

// Sanitize redacts sensitive data embedded in text: credentials in URLs,
// PEM blocks (certificates, private keys, …) and base64-encoded PEM content.
// It is the entry point used by the log writer and the gomega formatter so
// every log line goes through the same sanitization.
func Sanitize(s string) string {
	return SanitizeBase64PEM(SanitizePEMBlocks(SanitizeURLCredentials(s)))
}
