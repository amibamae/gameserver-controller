package controllerruntime

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// referenceDelayReplies, when present, maps capabilities to how long the
// scripted adapters wait before answering them, as a slow but healthy
// dependency. The call still succeeds.
const referenceDelayReplies = "delay-replies.json"

// delayReplyIfRequested waits before a delayed capability answers, or until
// the call ends.
func (p *referenceProvider) delayReplyIfRequested(ctx context.Context, capability string) error {
	if !referenceFileExists(p.directory, referenceDelayReplies) {
		return nil
	}
	var delays map[string]time.Duration
	if err := referenceReadJSON(filepath.Join(p.directory, referenceDelayReplies), &delays); err != nil {
		return err
	}
	delay, ok := delays[capability]
	if !ok {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// DelayReplies makes each named capability answer only after its delay.
func (f ManagementReferenceFixture) DelayReplies(t *testing.T, delays map[string]time.Duration) {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceDelayReplies), delays); err != nil {
		t.Fatal(err)
	}
}

// StoredBackup identifies the backup object the scripted storage holds and
// its stored reference, by digest. A missing file is reported as such.
func (f ManagementReferenceFixture) StoredBackup(t *testing.T) string {
	t.Helper()
	parts := make([]string, 0, 2)
	for _, name := range []string{referenceStoredObjectFile, referenceStoredRefFile} {
		data, err := os.ReadFile(filepath.Join(f.f.dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			parts = append(parts, "missing")
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, fmt.Sprintf("%x", sha256.Sum256(data)))
	}
	return strings.Join(parts, "/")
}

// OpenWakeableWithReadinessAdapter is OpenWakeable with the game adapter
// whose readiness replies FailReadiness can spoil.
func (f ManagementReferenceFixture) OpenWakeableWithReadinessAdapter(t *testing.T) (*Runtime, string) {
	t.Helper()
	requireReferenceLocalStreams(t)
	original := f.f.backupConfigText(t, privateReferenceStreamRoot(t)) + referenceProvisionRestoreYAML + referenceAllowDestroyYAML
	game := f.f.processAdapterYAML(t, referenceGame, "game", false)
	override := strings.Replace(game, "TestHelperReferenceAdapter", "TestHelperReferenceStartReadinessAdapter", 1)
	text := strings.Replace(original, game, override, 1)
	if text == original {
		t.Fatal("could not select the scripted readiness adapter")
	}
	return f.f.openConfig(t, text), text
}

// FailReadiness makes later readiness checks report the required check
// unknown, so readiness is never proven.
func (f ManagementReferenceFixture) FailReadiness(t *testing.T) {
	t.Helper()
	if err := referenceWriteJSON(filepath.Join(f.f.dir, referenceReadinessOverrideFile), referenceReadinessOverride{CheckResult: "unknown"}); err != nil {
		t.Fatal(err)
	}
}
