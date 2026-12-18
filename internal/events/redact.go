package events

import (
	"bytes"
	"encoding/json"
	"regexp"
)

// secretPatterns match common credential formats that agents may echo in tool
// calls or output. Matches are replaced before events are persisted or streamed.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\bsk-(?:ant-|proj-)?[A-Za-z0-9_\-]{20,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{30,}`),
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9\-]{10,}`),
	regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}`),
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/\-]{20,}=*`),
	regexp.MustCompile(`\btok_[0-9a-f]{32}\b`),
	regexp.MustCompile(`(?i)([?&]token=|reeve_token=)[0-9a-f]{32,}`),
}

const redactedMarker = "[REDACTED]"

// RedactSecrets replaces likely secrets in s. It reports whether anything changed.
func RedactSecrets(s string) (string, bool) {
	out := s
	for _, re := range secretPatterns {
		if re.NumSubexp() == 1 {
			out = re.ReplaceAllString(out, "${1}"+redactedMarker)
		} else {
			out = re.ReplaceAllString(out, redactedMarker)
		}
	}
	return out, out != s
}

// RedactJSON redacts string values inside a marshalled JSON payload without
// allowing patterns (such as multi-line PEM regexes) to cross JSON syntax
// boundaries. It returns the resulting JSON bytes and whether anything changed.
func RedactJSON(raw []byte) ([]byte, bool) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		out, changed := RedactSecrets(string(raw))
		if !changed {
			return raw, false
		}
		if b, merr := json.Marshal(out); merr == nil {
			return b, true
		}
		return []byte(`"[REDACTED]"`), true
	}
	redacted, changed := redactValue(v)
	if !changed {
		return raw, false
	}
	b, err := json.Marshal(redacted)
	if err != nil {
		return []byte(`"[REDACTED]"`), true
	}
	return b, true
}

func redactValue(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		return RedactSecrets(x)
	case []any:
		changed := false
		for i, elem := range x {
			r, c := redactValue(elem)
			if c {
				x[i] = r
				changed = true
			}
		}
		return x, changed
	case map[string]any:
		changed := false
		for k, elem := range x {
			r, c := redactValue(elem)
			if c {
				x[k] = r
				changed = true
			}
		}
		return x, changed
	default:
		return v, false
	}
}
