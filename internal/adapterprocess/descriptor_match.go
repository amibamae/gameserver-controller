package adapterprocess

import (
	"cmp"
	"reflect"
	"slices"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// sameDescriptor reports whether two descriptors are equal apart from the
// order of their versions, permissions, and capabilities, which carries no
// meaning. Repeated entries count, and everything else must match exactly.
func sameDescriptor(left, right adapter.Descriptor) bool {
	return reflect.DeepEqual(orderedDescriptor(left), orderedDescriptor(right))
}

// orderedDescriptor returns a copy of d with those lists sorted. Registered
// capability names are unique, so sorting by name is enough.
func orderedDescriptor(d adapter.Descriptor) adapter.Descriptor {
	d.ProtocolVersions = sortedCopy(d.ProtocolVersions)
	d.ContractVersions = sortedCopy(d.ContractVersions)
	d.RequiredPermissions = sortedCopy(d.RequiredPermissions)
	d.Capabilities = slices.Clone(d.Capabilities)
	for i := range d.Capabilities {
		d.Capabilities[i].RequiredPermissions = sortedCopy(d.Capabilities[i].RequiredPermissions)
	}
	slices.SortStableFunc(d.Capabilities, func(a, b adapter.Capability) int { return cmp.Compare(a.Name, b.Name) })
	return d
}

func sortedCopy(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return values
}
