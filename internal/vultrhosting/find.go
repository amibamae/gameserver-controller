package vultrhosting

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/amibamae/gameserver-controller/internal/vultrapi"
)

// maxMatches is enough to tell zero, one, and duplicate instances apart.
const maxMatches = 2

var resourceKeyPattern = regexp.MustCompile(`^gsc-[a-f0-9]{64}$`)

type findInput struct {
	ResourceKey string `json:"resource_key"`
}

type findMatch struct {
	InstanceRef instanceRef `json:"instance_ref"`
	State       string      `json:"state"`
}

type findOutput struct {
	ResourceKey       string      `json:"resource_key"`
	InventoryComplete bool        `json:"inventory_complete"`
	Matches           []findMatch `json:"matches"`
	ObservedAt        string      `json:"observed_at"`
}

// findByResourceKey looks up instances whose Vultr label is exactly the
// controller resource key that hosting.instance.create sets. It reads the
// complete account inventory, which the client checks against meta.total and
// for duplicate IDs, and filters labels itself. Labels are editable in Vultr,
// so a match is a reconciliation candidate, not proof that the controller owns
// the instance. It does not read tags, and supervised-pilot instances, which
// use gsc-managed-... labels, never match.
func (a *Adapter) findByResourceKey(ctx context.Context, input json.RawMessage) (any, error) {
	var request findInput
	if err := decodeStrict(input, &request); err != nil || !resourceKeyPattern.MatchString(request.ResourceKey) {
		return nil, errors.New("invalid Vultr resource key lookup input")
	}
	matches, err := a.resourceMatches(ctx, request.ResourceKey)
	if err != nil {
		return nil, err
	}
	return findOutput{ResourceKey: request.ResourceKey, InventoryComplete: true,
		Matches: matches, ObservedAt: a.observedAt()}, nil
}

// ActiveInstanceID returns a candidate for independent identity verification.
// A stopped or ambiguous label match is never sufficient for a private route.
func (a *Adapter) ActiveInstanceID(ctx context.Context, key string) (string, error) {
	if !resourceKeyPattern.MatchString(key) {
		return "", errors.New("invalid Vultr resource key lookup input")
	}
	matches, err := a.resourceMatches(ctx, key)
	if err != nil {
		return "", err
	}
	if len(matches) != 1 || matches[0].State != "active" {
		return "", errors.New("Vultr inventory requires exactly one active resource match")
	}
	return matches[0].InstanceRef.ExternalID, nil
}

func (a *Adapter) resourceMatches(ctx context.Context, key string) ([]findMatch, error) {
	var instances []vultrapi.Instance
	err := a.withToken(func(token []byte) error {
		var listErr error
		instances, listErr = a.client.ListInstances(ctx, token)
		return listErr
	})
	if err != nil {
		return nil, errors.New("Vultr inventory lookup failed; matches are unknown")
	}
	return a.matches(instances, key), nil
}

// matches keeps distinct instances whose label is exactly key, at most two.
func (a *Adapter) matches(instances []vultrapi.Instance, key string) []findMatch {
	matches := []findMatch{}
	seen := map[string]bool{}
	for _, instance := range instances {
		if instance.Label != key || instance.ID == "" || seen[instance.ID] {
			continue
		}
		seen[instance.ID] = true
		ref := instanceRef{AdapterID: a.config.AdapterID, EnvironmentID: a.config.EnvironmentID, ResourceKind: resourceKind, ExternalID: instance.ID}
		matches = append(matches, findMatch{InstanceRef: ref, State: instanceState(instance)})
		if len(matches) == maxMatches {
			break
		}
	}
	return matches
}
