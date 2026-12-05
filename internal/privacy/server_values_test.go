package privacy

import "testing"

const (
	testServerIPv4 = "203.0.113.7"
	testServerIPv6 = "2001:db8::1"
	testServerUUID = "123e4567-e89b-12d3-a456-426614174000"
)

func newTestFilter(t *testing.T) *Filter {
	t.Helper()
	f, err := NewFilter([]string{testServerIPv4, testServerIPv6, testServerUUID})
	if err != nil {
		t.Fatalf("NewFilter() error = %v", err)
	}
	return f
}

func TestFilterKeepsServerValues(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{"server IPv4", "server=203.0.113.7 up", "server=203.0.113.7 up"},
		{"server IPv4 with port", "bind 203.0.113.7:25565 ok", "bind 203.0.113.7:25565 ok"},
		{"server IPv4 ending a sentence", "listening on 203.0.113.7.", "listening on 203.0.113.7."},
		{"server IPv6 compressed", "server=2001:db8::1 up", "server=2001:db8::1 up"},
		{"server IPv6 other form", "server=2001:DB8:0:0:0:0:0:1 up", "server=2001:DB8:0:0:0:0:0:1 up"},
		{"server IPv4-mapped IPv6", "server=::ffff:203.0.113.7 up", "server=::ffff:203.0.113.7 up"},
		{"server UUID upper case", "instance=123E4567-E89B-12D3-A456-426614174000", "instance=123E4567-E89B-12D3-A456-426614174000"},
		{"player IPv4 redacted", "player ip=198.51.100.23 joined", "player ip=[REDACTED] joined"},
		{"player UUID redacted", "player=550e8400-e29b-41d4-a716-446655440000 joined", "player=[REDACTED] joined"},
		{"player IPv4 with port redacted", "from 198.51.100.23:51234", "from [REDACTED]:51234"},
		{"mixed line", "198.51.100.23 -> 203.0.113.7 uuid=550e8400-e29b-41d4-a716-446655440000 server=123e4567-e89b-12d3-a456-426614174000",
			"[REDACTED] -> 203.0.113.7 uuid=[REDACTED] server=123e4567-e89b-12d3-a456-426614174000"},
		{"lines kept", "203.0.113.7\n10.0.0.1\n", "203.0.113.7\n[REDACTED]\n"},
		{"hashes still redacted", "sha=a1b2c3d4e5f6789012345678901234567890123456789012345678901234abcd", "sha=[REDACTED]"},
		{"server IP prefix does not leak player IP", "ip=203.0.113.70 x", "ip=[REDACTED] x"},
	}
	f := newTestFilter(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(f.Apply([]byte(tc.input))); got != tc.want {
				t.Errorf("Apply(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestNewFilterRejectsOtherValues(t *testing.T) {
	cases := []struct{ value, want string }{
		{"mc.example.com", `privacy: server value "mc.example.com" is not an IP address or UUID`},
		{"", `privacy: server value "" is not an IP address or UUID`},
		{"203.0.113.7:25565", `privacy: server value "203.0.113.7:25565" is not an IP address or UUID`},
		{"x123e4567-e89b-12d3-a456-426614174000", `privacy: server value "x123e4567-e89b-12d3-a456-426614174000" is not an IP address or UUID`},
	}
	for _, tc := range cases {
		f, err := NewFilter([]string{tc.value})
		if f != nil || err == nil || err.Error() != tc.want {
			t.Errorf("NewFilter(%q) = %v, %v; want nil, %q", tc.value, f, err, tc.want)
		}
	}
}

func TestZeroFilterMatchesFilterLog(t *testing.T) {
	input := "ip=203.0.113.7 id=123e4567-e89b-12d3-a456-426614174000 at 10:30:00\nnext"
	if got, want := string((&Filter{}).Apply([]byte(input))), string(FilterLog([]byte(input))); got != want {
		t.Errorf("zero Filter = %q, FilterLog = %q", got, want)
	}
	if got, want := string(FilterLog([]byte(input))), "ip=[REDACTED] id=[REDACTED] at [REDACTED]\nnext"; got != want {
		t.Errorf("FilterLog = %q, want %q", got, want)
	}
}

func TestFilterMatchesMappedServerAddress(t *testing.T) {
	f, err := NewFilter([]string{"::ffff:198.51.100.99"})
	if err != nil {
		t.Fatalf("NewFilter() error = %v", err)
	}
	if got, want := string(f.Apply([]byte("server=198.51.100.99 up"))), "server=198.51.100.99 up"; got != want {
		t.Errorf("Apply() = %q, want %q", got, want)
	}
}
