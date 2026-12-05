// Package privacy provides best-effort redaction of common identifiers in log
// text. It is a denylist filter: it removes the patterns below and nothing
// else, so it is not a guarantee that filtered text holds no personal data.
// A Filter can keep known server IP addresses and UUIDs visible, because
// server data may be shared; player data is still redacted.
package privacy

import (
	"regexp"
	"strings"
)

// redacted replaces every matched value.
const redacted = "[REDACTED]"

var (
	ipPattern = regexp.MustCompile(`\b(\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3})\b|` +
		`\b(?:[0-9a-fA-F]{1,4}:){7}[0-9a-fA-F]{1,4}\b|` +
		`\b(?:[0-9a-fA-F]{1,4}:){1,7}:\b|` +
		`\b(?:[0-9a-fA-F]{1,4}:){1,6}:[0-9a-fA-F]{1,4}\b|` +
		`\b(?:[0-9a-fA-F]{1,4}:){1,5}\(([\d.]+)\)\b|` +
		`\b(?:[0-9a-fA-F]{1,4}:){1,4}(:[0-9a-fA-F]{1,4}){1,2}\b|` +
		`\b(?:[0-9a-fA-F]{1,4}:){1,3}\(([\d.]+)\)|` +
		`\b(?:[0-9a-fA-F]{1,4}:){1,2}(:[0-9a-fA-F]{1,4}){1,3}\b|` +
		`\b[0-9a-fA-F]{1,4}(:[0-9a-fA-F]{1,4}){1,4}\b|` +
		`\b([0-9a-fA-F]{1,4}:){1,2}(:[0-9a-fA-F]{1,4}){1,5}\b`)
	uuidPattern = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	shaPattern  = regexp.MustCompile(`\b([a-fA-F0-9]{64,96})\b`)
	// base64Pattern matches a padded base64 run of at least 20 characters
	// that ends at a space or the end of the line. The second group keeps
	// the delimiter so the surrounding text is unchanged.
	base64Pattern = regexp.MustCompile(`\b([A-Za-z0-9+/]{20,}={1,2})( |$)`)
)

// FilterLog redacts IP addresses, UUIDs, 64 to 96 character hex strings and
// padded base64 strings in each line of log. Line breaks are preserved. It
// keeps no server values; use NewFilter for that.
func FilterLog(log []byte) []byte {
	return (&Filter{}).Apply(log)
}

// Apply redacts log like FilterLog, except that the server IP addresses and
// UUIDs given to NewFilter stay visible.
func (f *Filter) Apply(log []byte) []byte {
	lines := strings.Split(string(log), "\n")
	for i, line := range lines {
		line = f.redactIPs(line)
		line = uuidPattern.ReplaceAllStringFunc(line, f.redactUnlessServerUUID)
		line = shaPattern.ReplaceAllString(line, redacted)
		lines[i] = base64Pattern.ReplaceAllString(line, redacted+"${2}")
	}
	return []byte(strings.Join(lines, "\n"))
}
