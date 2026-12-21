package controllerruntime_test

import (
	"crypto/rand"
	"os"
	"testing"
	"time"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

type paperScenario struct {
	lobby   *paperServer
	world   []byte
	markers paperMarkers
}

func TestVelocityPaperWake(t *testing.T) {
	if os.Getenv("GSC_PAPER_JAR") == "" {
		t.Skip("requires a separately authorized isolated Paper run")
	}
	if os.Getenv("GSC_OFFLINE_CONTROLLER") == "" || os.Geteuid() == 0 {
		t.Fatal("requires an unprivileged isolated controller run")
	}
	binary := isolatedController(t)
	world, markers := seedPaperWorld(t)
	paper := &paperScenario{launchPaper(t, nil), world, markers}
	fixture := runtime.NewManagementReferenceFixture(t)
	wake, seed := fixture.PreparePaperWake(t, offlineGuest, world)
	exerciseEnrolledWake(t, binary, "hostname", fixture, wake, seed, paper)
}

// Check the exact stored object in a separate, disposable JVM before
// simulated retirement. Never reuse its working directory on the new VM.
func (p *paperScenario) verifyStoredWorld(t *testing.T, stored []byte) {
	t.Helper()
	server := directPaper(t, stored)
	server.loadMarkerChunk(t)
	server.checkTerrain(t, p.markers)
	server.checkInventory(t, p.markers)
	server.stop()
	if t.Failed() {
		t.Fatal("Paper readback did not stop cleanly")
	}
	t.Logf("independent Paper readback before retirement: tick=%d diamond_block=(%d,64,8) First hotbar.4=%d emeralds", p.markers.tick, p.markers.x, p.markers.count)
}

func (p *paperScenario) checkPair(t *testing.T, address string, gate *provisionGate, wake *runtime.EnrolledWake, backup string) string {
	t.Helper()
	// Connect both command clients first so the held operation poll is short.
	old := joinPaperProxy(t, address, "Return", "lobby.test")
	p.lobby.expect(t, "Return joined the game", 8*time.Second)
	second := joinPaperProxy(t, address, "Second", "lobby.test")
	p.lobby.expect(t, "Second joined the game", 8*time.Second)
	first := joinPaperProxy(t, address, "First", "survival.test")
	first.expect(t, "Waiting for survival.")
	id := gate.accepted(t)
	for _, client := range []*paperClient{second, old} {
		if err := mcWrite(client, 5, mcString("gsc server survival")); err != nil {
			t.Fatal(err)
		}
		client.expect(t, "Waiting for survival.")
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	gate.release()
	// Enrollment remains blocked. A new connection with the same offline
	// identity must have no reservation when the route becomes available.
	p.lobby.expect(t, "Return left the game", 8*time.Second)
	replacement := joinPaperProxy(t, address, "Return", "lobby.test")
	p.lobby.expectCount(t, "Return joined the game", 2, 8*time.Second)

	// Start a new JVM with only the controller-restored data. Execution cannot
	// succeed until the new process answers a command against this world.
	restored := wake.PaperStart(t, p.world)
	destination := launchPaper(t, restored)
	destination.loadMarkerChunk(t)
	destination.checkTerrain(t, p.markers)
	wake.PaperReadback(t)
	wake.Enroll(t, backup, destination.addr)
	first.expect(t, "Connecting to survival.")
	second.expect(t, "Connecting to survival.")
	destination.expect(t, "First joined the game", 8*time.Second)
	destination.expect(t, "Second joined the game", 8*time.Second)
	destination.checkInventory(t, p.markers)
	p.confirmPlayers(t, destination, first, second, replacement)
	t.Logf("accepted=%s world=%d bytes restored daytime=%d diamond_block=(%d,64,8) First hotbar.4=%d emeralds destination=survival Paper 1.21.4 players=First,Second reconnected=Return@lobby", id, len(restored), p.markers.tick, p.markers.x, p.markers.count)
	return id
}

func (p *paperScenario) confirmPlayers(t *testing.T, destination *paperServer, first, second, replacement *paperClient) {
	t.Helper()
	marker := "arrived" + rand.Text()
	destination.command(t, "execute if entity @a[name=First] if entity @a[name=Second] run say "+marker)
	first.expect(t, marker)
	second.expect(t, marker)
	// A fresh challenge from the lobby proves the replacement is still
	// there after both transfers, even if earlier chat was buffered.
	lobbyMarker := "stillhere" + rand.Text()
	p.lobby.command(t, "execute if entity @a[name=Return] run say "+lobbyMarker)
	replacement.expect(t, lobbyMarker)
}
