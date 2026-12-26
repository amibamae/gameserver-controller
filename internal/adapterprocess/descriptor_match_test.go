package adapterprocess

import (
	"reflect"
	"slices"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
)

func TestRelaunchedAdapterMayListItsDescriptorInAnotherOrder(t *testing.T) {
	for mode, accepted := range map[string]bool{"wide": true, "wide-reordered": true, "wide-duplicate": false, "wide-changed": false} {
		t.Run(mode, func(t *testing.T) {
			f := startRelaunchFixture(t, "wide,"+mode)
			f.killChild(t)
			err := f.invoke(t.Context(), "first")
			if !accepted {
				assertRelaunchError(t, err, changedCall)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f.assertCalls(t, "first")
		})
	}
}

func TestSameDescriptorIgnoresOnlyInsignificantOrder(t *testing.T) {
	wide := func(change func(*adapter.Descriptor)) adapter.Descriptor {
		descriptor := fakeDescriptor("1.0.0", capabilityRef)
		widenDescriptor(&descriptor)
		descriptor.StreamTransportProfiles = []string{"a", "b"}
		change(&descriptor)
		return descriptor
	}
	// Not in name order, so that sorting it in place would show below.
	reversed := func(d *adapter.Descriptor) { slices.Reverse(d.Capabilities) }
	registered := wide(reversed)
	for name, test := range map[string]struct {
		change func(*adapter.Descriptor)
		same   bool
	}{
		"all lists reordered":           {wideDescriptors["wide-reordered"], true},
		"protocol version repeated":     {func(d *adapter.Descriptor) { d.ProtocolVersions = append(d.ProtocolVersions, "1.0.0") }, false},
		"contract version repeated":     {func(d *adapter.Descriptor) { d.ContractVersions[1] = "1" }, false},
		"permission repeated":           {func(d *adapter.Descriptor) { d.RequiredPermissions[1] = "hosting:read" }, false},
		"capability repeated":           {wideDescriptors["wide-duplicate"], false},
		"capability permission changed": {func(d *adapter.Descriptor) { d.Capabilities[1].RequiredPermissions[0] = "hosting:other" }, false},
		"capability permissions moved": {func(d *adapter.Descriptor) {
			d.Capabilities[0].RequiredPermissions, d.Capabilities[1].RequiredPermissions = d.Capabilities[1].RequiredPermissions, d.Capabilities[0].RequiredPermissions
		}, false},
		"stream profiles reordered": {func(d *adapter.Descriptor) { slices.Reverse(d.StreamTransportProfiles) }, false},
	} {
		if got := sameDescriptor(wide(test.change), registered); got != test.same {
			t.Errorf("%s: same = %t, want %t", name, got, test.same)
		}
	}
	if !reflect.DeepEqual(registered, wide(reversed)) {
		t.Fatal("the comparison reordered the registered descriptor")
	}
}
