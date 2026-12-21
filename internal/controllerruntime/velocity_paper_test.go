package controllerruntime_test

import (
	"crypto/rand"
	"os"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

type paperScenario struct {
	lobby *paperServer
	level []byte
	tick  int
}

func TestVelocityPaperWake(t *testing.T) {
	if os.Getenv("GSC_PAPER_JAR") == "" {
		t.Skip("requires a separately authorized isolated Paper run")
	}
	if os.Getenv("GSC_OFFLINE_CONTROLLER") == "" || os.Geteuid() == 0 {
		t.Fatal("requires an unprivileged isolated controller run")
	}
	binary := isolatedController(t)
	level, tick := seedPaperLevel(t)
	paper := &paperScenario{launchPaper(t, nil), level, tick}
	fixture := runtime.NewManagementReferenceFixture(t)
	wake, seed := fixture.PreparePaperWake(t, offlineGuest, level)
	exerciseEnrolledWake(t, binary, "hostname", fixture, wake, seed, paper)
}

func (p *paperScenario) checkPair(t *testing.T, address string, gate *provisionGate, wake *runtime.EnrolledWake, backup string) string {
	t.Helper()
	// Connect the command client first so the held operation poll is short.
	second := joinPaperProxy(t, address, "Second", "lobby.test")
	p.lobby.expect(t, "Second joined the game", 8*time.Second)
	first := joinPaperProxy(t, address, "First", "survival.test")
	first.expect(t, "Waiting for survival.")
	id := gate.accepted(t)
	if err := mcWrite(second, 5, mcString("gsc server survival")); err != nil {
		t.Fatal(err)
	}
	second.expect(t, "Waiting for survival.")
	gate.release()

	// Start a new JVM with only the controller-restored data. Execution cannot
	// succeed until the new process answers a command against this world.
	restored := wake.PaperStart(t, p.level)
	destination := launchPaper(t, restored)
	destination.checkClock(t, p.tick)
	wake.PaperReadback(t)
	wake.Enroll(t, backup, destination.addr)
	first.expect(t, "Connecting to survival.")
	second.expect(t, "Connecting to survival.")
	destination.expect(t, "First joined the game", 8*time.Second)
	destination.expect(t, "Second joined the game", 8*time.Second)
	marker := "arrived" + rand.Text()
	destination.command(t, "execute if entity @a[name=First] if entity @a[name=Second] run say "+marker)
	first.expect(t, marker)
	second.expect(t, marker)
	t.Logf("accepted=%s level.dat=%d bytes restored daytime=%d destination=survival Paper 1.21.4 players=First,Second", id, len(restored), p.tick)
	return id
}
