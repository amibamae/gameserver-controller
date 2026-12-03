package proxmoxapi

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestListNodes(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api2/json/nodes" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		respond(http.StatusOK, `{"data":[{"node":"pve01","status":"online","cpu":0.1},{"node":"pve-02","status":"offline"}]}`)(w, r)
	})
	nodes, err := client.ListNodes(context.Background(), testTokenBytes)
	if err != nil {
		t.Fatalf("ListNodes() error = %v", err)
	}
	want := []Node{{Name: "pve01", Status: "online"}, {Name: "pve-02", Status: "offline"}}
	if len(nodes) != len(want) || nodes[0] != want[0] || nodes[1] != want[1] {
		t.Fatalf("ListNodes() = %+v, want %+v", nodes, want)
	}
}

func TestListNodesRejectsInvalidNodeName(t *testing.T) {
	for _, name := range []string{"", "pve/../x", "-pve", "pve.example"} {
		client := newTestClient(t, respond(http.StatusOK, `{"data":[{"node":"`+name+`","status":"online"}]}`))
		_, err := client.ListNodes(context.Background(), testTokenBytes)
		if !errors.Is(err, ErrInvalidResponse) {
			t.Fatalf("node %q: error = %v, want ErrInvalidResponse", name, err)
		}
	}
}
