package events

import "regexp"

// secretPatterns match common credential formats that agents may echo in tool
// calls or output. Matches are replaced before events are persisted or streamed.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\bsk-(?:ant-|proj-)?[A-Za-z0-9_\-]{20,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{30,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9\-]{10,}`),
	regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}`),
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/\-]{20,}=*`),
}

const redactedMarker = "[REDACTED]"

// RedactSecrets replaces likely secrets in s. It reports whether anything changed.
func RedactSecrets(s string) (string, bool) {
	out := s
	for _, re := range secretPatterns {
		out = re.ReplaceAllString(out, redactedMarker)
	}
	return out, out != s
}
