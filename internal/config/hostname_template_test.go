package config

import (
	"reflect"
	"testing"
)

// templateServer returns a server whose backends take their hostnames from
// template, so collisions come only from the generated names.
func templateServer(id, environment, template string, backends ...NetworkBackend) ServerProfile {
	return ServerProfile{ID: id, EnvironmentID: environment, Network: &ServerNetwork{
		JoinMode: "proxy", Proxy: "proxy.velocity", DNS: "dns.cloudflare",
		BackendHostnameTemplate: template, Backends: backends,
	}}
}

// TestGeneratedBackendHostnamesAreUnique covers integrations requirement
// "two backends never share a managed backend hostname, whether the names are
// set per backend or generated from a naming scheme" for generated names.
func TestGeneratedBackendHostnamesAreUnique(t *testing.T) {
	paper := NetworkBackend{ID: "paper-main", Port: 25565}
	explicit := ServerProfile{ID: "explicit", EnvironmentID: "staging", Network: &ServerNetwork{
		JoinMode: "proxy", Proxy: "proxy.velocity", DNS: "dns.cloudflare",
		Backends: []NetworkBackend{{ID: "paper-alt", AddressMode: "hostname", Hostname: "paper-main.mc.example.com", Port: 25565}},
	}}
	const secondTaken = "servers[1].network.backends[0] hostname is already used by servers[0].network.backends[0]"
	cases := map[string]struct {
		servers []ServerProfile
		want    []string
	}{
		"template without server or environment collides across servers": {
			[]ServerProfile{
				templateServer("alpha", "staging", "{backend}.mc.example.com", paper),
				templateServer("beta", "staging", "{backend}.mc.example.com", paper),
			},
			[]string{secondTaken},
		},
		"generated name collides with an explicit hostname": {
			[]ServerProfile{templateServer("alpha", "staging", "{backend}.mc.example.com", paper), explicit},
			[]string{secondTaken},
		},
		"explicit hostname collides with a later generated name": {
			[]ServerProfile{explicit, templateServer("alpha", "staging", "{backend}.mc.example.com", paper)},
			[]string{secondTaken},
		},
		"environment placeholder collides within one environment": {
			[]ServerProfile{
				templateServer("alpha", "staging", "{backend}.{environment}.mc.example.com", paper),
				templateServer("beta", "staging", "{backend}.{environment}.mc.example.com", paper),
			},
			[]string{secondTaken},
		},
		"environment placeholder separates environments": {
			[]ServerProfile{
				templateServer("alpha", "staging", "{backend}.{environment}.mc.example.com", paper),
				templateServer("beta", "production", "{backend}.{environment}.mc.example.com", paper),
			},
			nil,
		},
		"server placeholder separates servers": {
			[]ServerProfile{
				templateServer("alpha", "staging", "{backend}.{server}.mc.example.com", paper),
				templateServer("beta", "staging", "{backend}.{server}.mc.example.com", paper),
			},
			nil,
		},
		"instance address backends have no managed hostname": {
			[]ServerProfile{
				templateServer("alpha", "staging", "{backend}.mc.example.com", NetworkBackend{ID: "paper-main", AddressMode: "instance_ip", Port: 25565}),
				templateServer("beta", "staging", "{backend}.mc.example.com", NetworkBackend{ID: "paper-main", AddressMode: "instance_ip", Port: 25565}),
			},
			nil,
		},
		"every later duplicate names the first owner": {
			[]ServerProfile{
				templateServer("alpha", "staging", "{backend}.mc.example.com", paper),
				templateServer("beta", "staging", "{backend}.mc.example.com", paper),
				templateServer("gamma", "staging", "{backend}.mc.example.com", paper),
			},
			[]string{secondTaken, "servers[2].network.backends[0] hostname is already used by servers[0].network.backends[0]"},
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			var problems []string
			validateUniqueBackendHostnames(&problems, test.servers)
			if !reflect.DeepEqual(problems, test.want) {
				t.Fatalf("problems = %q, want %q", problems, test.want)
			}
		})
	}
}
