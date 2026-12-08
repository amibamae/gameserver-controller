package controllerruntime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amibamae/gameserver-controller/internal/adapter"
	"github.com/amibamae/gameserver-controller/internal/adapterprocess"
	"github.com/amibamae/gameserver-controller/internal/fakeadapter"
	"github.com/amibamae/gameserver-controller/internal/schemaregistry"
)

const (
	referenceStartApplied       = "start-applied-before-expiry.json"
	referenceStartReplyReleased = "release-start-reply.json"
)

func (f ManagementReferenceFixture) OpenWithHeldStartReply(t *testing.T) *Runtime {
	t.Helper()
	original := f.f.configText(t, false)
	execution := f.f.processAdapterYAML(t, referenceExecution, "execution", false)
	held := strings.Replace(execution, "TestHelperReferenceAdapter", "TestHelperReferenceHoldStartReply", 1)
	configured := strings.Replace(original, execution, held, 1)
	if configured == original {
		t.Fatal("could not select the scripted execution adapter")
	}
	controller := f.f.openConfig(t, configured)
	cleanupReferenceController(t, controller)
	t.Cleanup(func() {
		if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceStartReplyReleased), "release"); err != nil {
			t.Error(err)
		}
	})
	return controller
}

func (f ManagementReferenceFixture) WaitForHeldStartReply(t *testing.T, ctx context.Context) {
	t.Helper()
	if _, err := pollReferenceMarker(ctx, filepath.Join(f.f.dir, referenceStartApplied)); err != nil {
		t.Fatalf("wait for the held start reply: %v", err)
	}
}

func (f ManagementReferenceFixture) ReleaseHeldStartReply(t *testing.T) {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceStartReplyReleased), "release"); err != nil {
		t.Fatal(err)
	}
}

type referenceHoldStartReply struct {
	*referenceProvider
}

func (p referenceHoldStartReply) Invoke(ctx context.Context, req adapter.InvokeRequest) (adapter.InvokeResponse, error) {
	reply, err := p.referenceProvider.Invoke(ctx, req)
	if err != nil || req.Params.Capability != "execution.unit.start" {
		return reply, err
	}
	if err := referenceWriteJSON(filepath.Join(p.directory, referenceStartApplied), "unit started"); err != nil {
		return adapter.InvokeResponse{}, err
	}
	if _, err := pollReferenceMarker(ctx, filepath.Join(p.directory, referenceStartReplyReleased)); err != nil {
		return adapter.InvokeResponse{}, err
	}
	return reply, nil
}

func TestHelperReferenceHoldStartReply(t *testing.T) {
	if os.Getenv(referenceAdapterEnv) != referenceExecution {
		return
	}
	schemas, err := schemaregistry.Load()
	if err != nil {
		t.Fatal(err)
	}
	provider := referenceHoldStartReply{&referenceProvider{
		Scripted:  fakeadapter.New(referenceDescriptor(referenceExecution, schemas.ProtocolVersion())),
		directory: os.Getenv(referenceDirectoryEnv),
	}}
	if err := adapterprocess.Serve(context.Background(), provider, os.Stdin, os.Stdout, adapterprocess.ServeOptions{Schemas: schemas}); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}
