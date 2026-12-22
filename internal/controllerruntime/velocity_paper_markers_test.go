package controllerruntime_test

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type paperPlayerMarker struct{ name, uuid, slot, item, chest string }

var paperPlayers = [...]paperPlayerMarker{
	{"First", "2f119bfe-a6bb-3983-8c44-17ec4196e6b4", "hotbar.4", "emerald", "amethyst_shard"},
	{"Second", "424ac88b-7531-3224-8934-922380568a46", "hotbar.7", "gold_ingot", "lapis_lazuli"},
}

type paperBlock struct {
	dimension, block string
	x                int
}

type paperMarkers struct {
	tick   int
	blocks []paperBlock
	counts [2]int
}

// Region indices use floor division by 512. Cover -1, 0 and +1 even
// when the randomized offset is near a chunk boundary.
func newPaperMarkers(v int) paperMarkers {
	x := 1 + v%14
	return paperMarkers{tick: 13000 + v, counts: [2]int{2 + v%29, 33 + v%30}, blocks: []paperBlock{
		{"overworld", "diamond_block", x},
		{"overworld", "gold_block", x - 512},
		{"overworld", "emerald_block", x + 512},
		{"the_nether", "lapis_block", x},
		{"the_end", "bedrock", x},
	}}
}

func (m paperMarkers) String() string {
	parts := []string{fmt.Sprintf("tick=%d", m.tick)}
	for _, b := range m.blocks {
		parts = append(parts, fmt.Sprintf("%s/%s=(%d,64,8)", b.dimension, b.block, b.x))
	}
	for i, p := range paperPlayers {
		parts = append(parts, fmt.Sprintf("%s %s=%dx%s enderchest.0=%dx%s", p.name, p.slot, m.counts[i], p.item, m.counts[1-i], p.chest))
	}
	return strings.Join(parts, " ")
}

func seedPaperWorld(t *testing.T) ([]byte, paperMarkers) {
	t.Helper()
	seed := directPaper(t, nil)
	n, err := rand.Int(rand.Reader, big.NewInt(9000))
	if err != nil {
		t.Fatal(err)
	}
	m := newPaperMarkers(int(n.Int64()))
	seed.loadMarkerChunks(t, m)
	seed.placeMarkers(t, m)
	seed.checkTerrain(t, m)
	seed.checkInventory(t, m)
	seed.stop()
	if t.Failed() {
		t.Fatal("Paper seed did not stop cleanly")
	}
	data, err := capturePaperWorld(seed.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("stopped Paper seed: %s", m)
	return data, m
}

// Only the original server writes gameplay markers. Restores may load
// chunks, but never repair a missing block, score, advancement or stack.
func (s *paperServer) placeMarkers(t *testing.T, m paperMarkers) {
	t.Helper()
	s.command(t, "gamerule doDaylightCycle false")
	s.command(t, fmt.Sprintf("time set %d", m.tick))
	s.command(t, "scoreboard objectives add gsc_clock dummy")
	s.command(t, fmt.Sprintf("scoreboard players set #saved gsc_clock %d", m.tick))
	for _, b := range m.blocks {
		s.command(t, fmt.Sprintf("execute in minecraft:%s run setblock %d 64 8 minecraft:%s", b.dimension, b.x, b.block))
	}
	for i, p := range paperPlayers {
		s.command(t, fmt.Sprintf("item replace entity %s %s with minecraft:%s %d", p.name, p.slot, p.item, m.counts[i]))
		s.command(t, fmt.Sprintf("item replace entity %s enderchest.0 with minecraft:%s %d", p.name, p.chest, m.counts[1-i]))
		s.command(t, "advancement grant "+p.name+" only minecraft:story/root")
	}
}

// Force-loading is asynchronous. Request the chunks together and wait for
// all five in the proper dimensions before issuing any block commands.
func (s *paperServer) loadMarkerChunks(t *testing.T, m paperMarkers) {
	t.Helper()
	var loaded strings.Builder
	for _, b := range m.blocks {
		s.command(t, fmt.Sprintf("execute in minecraft:%s run forceload add %d 8", b.dimension, b.x))
		fmt.Fprintf(&loaded, " in minecraft:%s if loaded %d 64 8", b.dimension, b.x)
	}
	marker := "loaded" + rand.Text()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		s.command(t, "execute"+loaded.String()+" run say "+marker)
		time.Sleep(100 * time.Millisecond)
		data, err := os.ReadFile(filepath.Join(s.dir, "console.log"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "[Server] "+marker) {
			return
		}
	}
	t.Fatal("Paper never loaded all marker chunks")
}

func (s *paperServer) checkTerrain(t *testing.T, m paperMarkers) {
	t.Helper()
	marker := "terrain" + rand.Text()
	// Reset the query result to prevent a stale score masking a failed query.
	s.command(t, "scoreboard players reset #now gsc_clock")
	s.command(t, "execute store result score #now gsc_clock run time query daytime")
	var conditions strings.Builder
	fmt.Fprintf(&conditions, "execute if score #now gsc_clock matches %d if score #saved gsc_clock = #now gsc_clock", m.tick)
	for _, b := range m.blocks {
		fmt.Fprintf(&conditions, " in minecraft:%s if block %d 64 8 minecraft:%s", b.dimension, b.x, b.block)
	}
	s.command(t, conditions.String()+" run say "+marker)
	s.expect(t, "[Server] "+marker, 5*time.Second)
}

func (s *paperServer) checkInventory(t *testing.T, m paperMarkers) {
	t.Helper()
	for i, p := range paperPlayers {
		marker := "inventory" + p.name + rand.Text()
		const query = "execute if entity @a[name=%s,advancements={minecraft:story/root=true}]" +
			" if items entity %s %s minecraft:%s[count=%d]" +
			" if items entity %s enderchest.0 minecraft:%s[count=%d] run say %s"
		s.command(t, fmt.Sprintf(query, p.name, p.name, p.slot, p.item, m.counts[i],
			p.name, p.chest, m.counts[1-i], marker))
		s.expect(t, "[Server] "+marker, 5*time.Second)
	}
}
