package controllerruntime

import (
	"fmt"
	"testing"
)

func TestReferenceControllerRejectsDuplicateExecutionUnit(t *testing.T) {
	f := prepareReferenceFixture(t)
	value := f.load(t, f.configText(t, false))
	second := value.Servers[0]
	second.ID = "reference-paper-shadow"
	value.Servers = append(value.Servers, second)

	controller, err := f.build(t, value, f.credentials)
	if controller != nil {
		cleanupReferenceController(t, controller)
	}
	want := fmt.Sprintf("reference servers %s and %s select the same execution unit", referenceServer, second.ID)
	runtimeR6AssertBuildError(t, controller, err, want)
	runtimeR6AssertStoreReleased(t, f.fixture)
	for _, category := range []string{"hosting", "execution", "game"} {
		assertReferenceCalls(t, f.dir, category, []string{})
	}
}
