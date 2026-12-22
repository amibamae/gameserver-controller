package controllerruntime_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

func writeSyntheticPaperFiles(t *testing.T, dir string, names []string) {
	t.Helper()
	for i, name := range names {
		putPaperFile(t, dir, name, []byte{0xff, 0, byte(i)})
	}
}

func TestPaperWorldRoundTrip(t *testing.T) {
	seed, restored := t.TempDir(), t.TempDir()
	// Extra regions, terrain sidecars, saved data and another player must
	// survive even though none of their names appears in the required set.
	names := append(requiredPaperFiles(),
		"world/region/r.-4.5.mca",
		"world/region/c.4.-3.mcc",
		"world/poi/r.-3.0.mca",
		"world/entities/r.3.4.mca",
		"world/data/map_14.dat",
		"world/uid.dat",
		"world/level.dat_old",
		"world/playerdata/00000000-0000-4000-8000-000000000099.dat",
		"world_nether/level.dat",
		"world_nether/DIM-1/data/raids.dat",
		"world_the_end/DIM1/region/r.1.2.mca",
		"world_nether/data/chunks.dat",
	)
	excluded := []string{
		"world/plugins/untrusted.jar",
		"world/playerdata/other.dat",
		"world/paper-world.yml",
		"world/session.lock",
		"world/datapacks/custom.zip",
		"world_nether/DIM-1/region/evil.jar",
	}
	writeSyntheticPaperFiles(t, seed, names)
	writeSyntheticPaperFiles(t, seed, excluded)
	data, err := capturePaperWorld(seed)
	if err != nil {
		t.Fatal(err)
	}
	stagePaperWorld(t, restored, data)
	for i, name := range names {
		got, err := os.ReadFile(filepath.Join(restored, name))
		if err != nil || !bytes.Equal(got, []byte{0xff, 0, byte(i)}) {
			t.Fatalf("wrong restored file %s: %v", name, err)
		}
	}
	for _, name := range excluded {
		if _, err := os.Stat(filepath.Join(restored, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected restored path %s: %v", name, err)
		}
	}
}

func TestPaperWorldRequiresAllFiles(t *testing.T) {
	dir := t.TempDir()
	names := requiredPaperFiles()
	writeSyntheticPaperFiles(t, dir, names)
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := capturePaperWorld(dir); err == nil || err.Error() != "missing Paper world file "+name {
			t.Fatalf("missing %s: %v", name, err)
		}
		putPaperFile(t, dir, name, nil)
		if _, err := capturePaperWorld(dir); err == nil || err.Error() != "capture "+name+": invalid Paper world file" {
			t.Fatalf("empty %s: %v", name, err)
		}
		putPaperFile(t, dir, name, []byte("saved"))
	}
}

func TestPaperWorldRefusesLink(t *testing.T) {
	dir := t.TempDir()
	writeSyntheticPaperFiles(t, dir, requiredPaperFiles())
	if err := os.Symlink(filepath.Join(dir, "world", "level.dat"), filepath.Join(dir, "world", "region", "r.5.5.mca")); err != nil {
		if errors.Is(err, os.ErrPermission) {
			t.Skip("symlinks unavailable on this host")
		}
		t.Fatal(err)
	}
	if _, err := capturePaperWorld(dir); err == nil || err.Error() != "link in Paper world" {
		t.Fatalf("linked region: %v", err)
	}
}

func paperTestEntries(names ...string) []byte {
	data := binary.BigEndian.AppendUint32(nil, uint32(len(names)))
	for _, name := range names {
		data = binary.BigEndian.AppendUint16(data, uint16(len(name)))
		data = binary.BigEndian.AppendUint32(data, 1)
		data = append(data, name...)
		data = append(data, 42)
	}
	return data
}

func TestPaperWorldRejectsUnsafePaths(t *testing.T) {
	for _, name := range []string{
		"world/../world/level.dat",
		"/world/level.dat",
		"world//level.dat",
		"world\\level.dat",
		"world/region/r.0.0.mca.jar",
		"world/data/../plugins/evil.jar",
		"world/data/a.dat:stream",
		"world/datapacks/data.dat",
		"world_the_end/DIM-1/region/r.0.0.mca",
		"world/stats/not-a-player.json",
		"world/region/r.0.1.mca\x00",
	} {
		if _, err := decodePaperWorld(paperTestEntries(name)); err == nil || err.Error() != "disallowed Paper world path" {
			t.Fatalf("path %q: %v", name, err)
		}
	}
}

func TestPaperWorldRejectsMalformedData(t *testing.T) {
	const level = "world/level.dat"
	one := paperTestEntries(level)
	empty := slices.Clone(one)
	binary.BigEndian.PutUint32(empty[6:10], 0)
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"oversized", make([]byte, runtime.PaperWorldLimit+1), "Paper world exceeds fixture limit"},
		{"no header", nil, "missing Paper world header"},
		{"no files", paperTestEntries(), "invalid Paper world file count"},
		{"too many", binary.BigEndian.AppendUint32(nil, maxPaperFiles+1), "invalid Paper world file count"},
		{"entry", one[:9], "truncated Paper world entry"},
		{"path", one[:11], "invalid Paper world path length"},
		{"empty", empty, "invalid Paper world file size"},
		{"truncated", one[:len(one)-1], "invalid Paper world file size"},
		{"duplicate", paperTestEntries(level, level), "duplicate or unordered Paper world file"},
		{"unordered", paperTestEntries(level, "world/data/map.dat"), "duplicate or unordered Paper world file"},
		{"missing", one, "missing Paper world file world/data/scoreboard.dat"},
		{"extra", append(slices.Clone(one), 1), "unexpected trailing Paper world data"},
	} {
		if _, err := decodePaperWorld(tc.data); err == nil || err.Error() != tc.want {
			t.Fatalf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestPaperMarkersSpanThreeRegionsAndPlayers(t *testing.T) {
	for _, seed := range []int{0, 8999} {
		m := newPaperMarkers(seed)
		regions := map[string]bool{}
		for _, b := range m.blocks {
			if b.dimension == "overworld" {
				regions[fmt.Sprintf("world/region/r.%d.0.mca", b.x>>9)] = true
			}
		}
		if len(regions) != 3 || m.counts[0] == m.counts[1] {
			t.Fatalf("markers: %s", m)
		}
		for region := range regions {
			if !slices.Contains(requiredPaperFiles(), region) {
				t.Fatalf("unprotected marker region %s", region)
			}
		}
	}
}
