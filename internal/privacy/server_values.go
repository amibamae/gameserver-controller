package privacy

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// ipCandidatePattern finds whole runs of IP address characters, so a
// compressed IPv6 address such as 2001:db8::1 is checked as one value even
// though ipPattern matches it in pieces.
var ipCandidatePattern = regexp.MustCompile(`[0-9A-Fa-f:.]+`)

// Filter redacts log text but keeps the server values it was built with.
// The zero value keeps nothing and behaves like FilterLog.
type Filter struct {
	serverIPs   map[netip.Addr]struct{}
	serverUUIDs map[string]struct{}
}

// NewFilter returns a Filter that keeps each of serverValues visible. Every
// value must be an IP address or a UUID that belongs to a server, never to a
// player. IP addresses match in any equivalent form (IPv6 case and
// compression, IPv4-mapped IPv6); UUIDs match without regard to case.
func NewFilter(serverValues []string) (*Filter, error) {
	f := &Filter{serverIPs: map[netip.Addr]struct{}{}, serverUUIDs: map[string]struct{}{}}
	for _, value := range serverValues {
		if addr, err := netip.ParseAddr(value); err == nil {
			f.serverIPs[addr.Unmap()] = struct{}{}
			continue
		}
		if !isUUID(value) {
			return nil, fmt.Errorf("privacy: server value %q is not an IP address or UUID", value)
		}
		f.serverUUIDs[strings.ToLower(value)] = struct{}{}
	}
	return f, nil
}

// isUUID reports whether value is exactly one UUID.
func isUUID(value string) bool {
	return len(value) == 36 && uuidPattern.FindString(value) == value
}

// redactIPs redacts IP addresses in line, skipping whole tokens that are
// server addresses. Text between server addresses is redacted exactly as
// FilterLog would.
func (f *Filter) redactIPs(line string) string {
	if len(f.serverIPs) == 0 {
		return ipPattern.ReplaceAllString(line, redacted)
	}
	var out strings.Builder
	last := 0
	for _, loc := range ipCandidatePattern.FindAllStringIndex(line, -1) {
		if !f.isServerIP(line[loc[0]:loc[1]]) {
			continue
		}
		out.WriteString(ipPattern.ReplaceAllString(line[last:loc[0]], redacted))
		out.WriteString(line[loc[0]:loc[1]])
		last = loc[1]
	}
	out.WriteString(ipPattern.ReplaceAllString(line[last:], redacted))
	return out.String()
}

// isServerIP reports whether token, with an optional port or a trailing
// full stop, is one of the server addresses.
func (f *Filter) isServerIP(token string) bool {
	token = strings.TrimSuffix(token, ".")
	if addr, err := netip.ParseAddr(token); err == nil {
		_, ok := f.serverIPs[addr.Unmap()]
		return ok
	}
	if addrPort, err := netip.ParseAddrPort(token); err == nil {
		_, ok := f.serverIPs[addrPort.Addr().Unmap()]
		return ok
	}
	return false
}

// redactUnlessServerUUID is a ReplaceAllStringFunc callback for uuidPattern.
func (f *Filter) redactUnlessServerUUID(uuid string) string {
	if _, ok := f.serverUUIDs[strings.ToLower(uuid)]; ok {
		return uuid
	}
	return redacted
}
