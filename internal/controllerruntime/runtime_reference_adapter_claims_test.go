package controllerruntime

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

const referenceClaimEnv = "GSC_TEST_REFERENCE_CLAIM"

// referenceClaims are the false declarations a misdeclaring adapter process
// can make about one capability. Every schema named here is registered, so
// only the reference profile's own requirement can refuse the claim.
var referenceClaims = map[string]func(prefix string, capability *adapter.Capability){
	"read-only":    func(_ string, c *adapter.Capability) { c.Mutating = false },
	"mutating":     func(_ string, c *adapter.Capability) { c.Mutating = true },
	"input":        func(prefix string, c *adapter.Capability) { c.InputSchemaURI = prefix + "game:install-input" },
	"output":       func(prefix string, c *adapter.Capability) { c.OutputSchemaURI = prefix + "game:install-output" },
	"next-version": func(_ string, c *adapter.Capability) { c.Version = "3" },
	"absent":       func(_ string, c *adapter.Capability) { c.Name = "hosting.unrelated" },
}

// TestReferenceControllerRefusesMisdeclaredCapabilities starts a controller
// whose adapter process misstates one capability. The core compares the
// declaration with what the reference profile requires, so the adapter cannot
// relabel a change as a read or answer under another contract. Startup stops
// before any adapter call.
func TestReferenceControllerRefusesMisdeclaredCapabilities(t *testing.T) {
	for _, tc := range []struct{ id, category, capability, claim string }{
		{referenceHosting, "hosting", "hosting.instance.create", "read-only"},
		{referenceExecution, "execution", "execution.unit.start", "read-only"},
		{referenceGame, "game", "game.install", "read-only"},
		{referenceHosting, "hosting", "hosting.instance.inspect", "mutating"},
		{referenceHosting, "hosting", "hosting.instance.create", "input"},
		{referenceHosting, "hosting", "hosting.instance.create", "output"},
		{referenceExecution, "execution", "execution.unit.inspect", "next-version"},
		{referenceHosting, "hosting", "hosting.instance.create", "absent"},
	} {
		t.Run(tc.capability+" "+tc.claim, func(t *testing.T) {
			f := prepareReferenceFixture(t)
			honest := f.processAdapterYAML(t, tc.id, tc.category, false)
			lying := strings.Replace(honest, "^TestHelperReferenceAdapter$", "^TestHelperMisdeclaringReferenceAdapter$", 1)
			lying = strings.Replace(lying, `"`+referenceChildRace+`"`, fmt.Sprintf("%q, %q", referenceChildRace, referenceClaimEnv+"="+tc.capability+" "+tc.claim), 1)
			value := f.load(t, replaceReferenceConfig(t, f.configText(t, false), honest, lying))
			assertReferenceStartupRefused(t, f, value, fmt.Sprintf("reference adapter %q lacks compatible %s", tc.id, tc.capability))
		})
	}
}

// referenceForeignHosting is a built-in hosting adapter bound to another
// environment than the reference server's.
const referenceForeignHosting = `
  - id: hosting.foreign
    category: hosting
    implementation: vultr
    secret_refs:
      api_token: {secret_ref: "systemd-credential://test-v1", purpose: read-only inspection}
    vultr: {environment_id: unused-production}
`

// TestReferenceControllerRefusesAdaptersAcrossEnvironments gives a server an
// adapter that belongs to another environment. An adapter bound by its own
// settings serves only that environment, and an adapter process, which
// reports no environment, may not serve two.
func TestReferenceControllerRefusesAdaptersAcrossEnvironments(t *testing.T) {
	t.Run("bound elsewhere", func(t *testing.T) {
		f := prepareReferenceFixture(t)
		value := f.load(t, replaceReferenceConfig(t, f.configText(t, false), "\nenvironments:\n", referenceForeignHosting+"environments:\n"))
		value.Servers[0].Adapters.Hosting = "hosting.foreign"
		assertReferenceStartupRefused(t, f, value, `reference adapter "hosting.foreign" is bound to a different environment`)
	})
	t.Run("unbound in two", func(t *testing.T) {
		f := prepareReferenceFixture(t)
		value := f.load(t, f.configText(t, false))
		other := value.Servers[0]
		other.ID, other.EnvironmentID = "reference-paper-production", "unused-production"
		value.Servers = append(value.Servers, other)
		assertReferenceStartupRefused(t, f, value, fmt.Sprintf("unbound reference adapter %q is configured in multiple environments", referenceHosting))
	})
}

func assertReferenceStartupRefused(t *testing.T, f referenceFixture, value config.Config, want string) {
	t.Helper()
	controller, err := f.build(t, value, f.credentials)
	if controller != nil {
		cleanupReferenceController(t, controller)
	}
	runtimeR6AssertBuildError(t, controller, err, fmt.Sprintf("server %s lifecycle.reference: %s", referenceServer, want))
	runtimeR6AssertStoreReleased(t, f.fixture)
	for _, category := range []string{"hosting", "execution", "game"} {
		assertReferenceCalls(t, f.dir, category, []string{})
	}
}

// TestHelperMisdeclaringReferenceAdapter serves the scripted adapter with one
// false declaration, over the production process transport.
func TestHelperMisdeclaringReferenceAdapter(t *testing.T) {
	name, claim, found := strings.Cut(os.Getenv(referenceClaimEnv), " ")
	if !found {
		return
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	descriptor := referenceDescriptor(os.Getenv(referenceAdapterEnv), schemas.ProtocolVersion())
	for index := range descriptor.Capabilities {
		if descriptor.Capabilities[index].Name == name {
			referenceClaims[claim]("urn:gameserver-controller:"+schemas.ProtocolVersion()+":", &descriptor.Capabilities[index])
		}
	}
	provider := &referenceProvider{Scripted: fakeadapter.New(descriptor), directory: os.Getenv(referenceDirectoryEnv)}
	if err := serveReferenceProvider(provider, schemas); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}
