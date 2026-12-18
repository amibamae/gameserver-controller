package schemaregistry

import (
	"io/fs"
	"sync"
	"testing"

	"github.com/amibamae/gameserver-controller/protocol"
)

// TestLoadSharesOneCompiledRegistry proves that callers of Load, including
// concurrent first callers, get one compiled registry that all of them can use.
// It starts with nothing compiled, because earlier tests already called Load.
func TestLoadSharesOneCompiledRegistry(t *testing.T) {
	loadEmbedded = newEmbeddedLoader()
	const callers = 8
	registries := make([]*Registry, callers)
	var group sync.WaitGroup
	for index := range registries {
		group.Go(func() {
			registry, err := Load()
			if err != nil {
				t.Errorf("load embedded registry: %v", err)
				return
			}
			schema := "urn:gameserver-controller:" + registry.ProtocolVersion() + ":common:external-resource-ref"
			if err := registry.ValidateJSON(schema, []byte(`{}`)); err == nil {
				t.Error("an empty external resource reference was accepted")
			}
			registries[index] = registry
		})
	}
	group.Wait()
	for index, registry := range registries {
		if registry == nil || registry != registries[0] {
			t.Fatalf("caller %d got registry %p, want the shared %p", index, registry, registries[0])
		}
	}
}

// TestLoadFromFSCompilesItsOwnRegistry proves that loading a package from a
// filesystem never returns or replaces the shared embedded registry.
func TestLoadFromFSCompilesItsOwnRegistry(t *testing.T) {
	shared := loadRegistry(t)
	root, err := fs.Sub(protocol.SchemaFiles(), "schemas")
	if err != nil {
		t.Fatal(err)
	}
	separate, err := LoadFromFS(root)
	if err != nil {
		t.Fatal(err)
	}
	if separate == shared {
		t.Fatal("LoadFromFS returned the shared registry")
	}
	if again := loadRegistry(t); again != shared {
		t.Fatal("LoadFromFS replaced the shared registry")
	}
}
