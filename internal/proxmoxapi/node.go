package proxmoxapi

import (
	"context"
	"regexp"
)

// nodePattern matches a Proxmox VE node name, which is a host name label.
var nodePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// Node is one cluster member as reported by GET /nodes. Additional fields
// are ignored for forward compatibility.
type Node struct {
	Name   string `json:"node"`
	Status string `json:"status"`
}

// ListNodes returns the cluster's nodes. A node with an invalid name makes
// the whole response invalid, so callers never act on a malformed identity.
func (c *Client) ListNodes(ctx context.Context, token []byte) ([]Node, error) {
	nodes, err := getData[[]Node](ctx, c, token, "nodes")
	if err != nil {
		return nil, err
	}
	for _, node := range nodes {
		if !validNode(node.Name) {
			return nil, ErrInvalidResponse
		}
	}
	return nodes, nil
}

func validNode(name string) bool {
	return nodePattern.MatchString(name)
}
