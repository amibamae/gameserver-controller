package controllerruntime_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"testing"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

// Paper 1.21.4 stores dimension data below three sibling roots. Only game
// data may cross the stream. Never extract settings, datapacks or executables.
const (
	maxPaperFiles  = 4096
	maxPaperPath   = 192
	paperUUID      = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"
	paperRoot      = "(world|world_nether|world_the_end)/"
	paperDimension = "(world|world_nether/DIM-1|world_the_end/DIM1)/"
)

var (
	paperMetadata  = regexp.MustCompile("^" + paperRoot + `(level\.dat(_old)?|uid\.dat)$`)
	paperRegion    = regexp.MustCompile("^" + paperDimension + `(region|entities|poi)/(r\.-?[0-9]{1,8}\.-?[0-9]{1,8}\.mca|c\.-?[0-9]{1,8}\.-?[0-9]{1,8}\.mcc)$`)
	paperSavedData = regexp.MustCompile("^" + "(" + paperRoot + "|" + paperDimension + ")" + `data/[a-zA-Z0-9_-]+\.dat$`)
	paperPlayer    = regexp.MustCompile(`^world/(playerdata/` + paperUUID + `\.dat(_old)?|(stats|advancements)/` + paperUUID + `\.json)$`)
)

func paperDataPath(path string) bool {
	if len(path) > maxPaperPath || !fs.ValidPath(path) {
		return false
	}
	return paperMetadata.MatchString(path) || paperRegion.MatchString(path) || paperSavedData.MatchString(path) || paperPlayer.MatchString(path)
}

// Required markers are a lower bound, never the list of files to capture.
func requiredPaperFiles() []string {
	names := []string{
		"world/level.dat",
		"world/data/scoreboard.dat",
		"world/region/r.-1.0.mca",
		"world/region/r.0.0.mca",
		"world/region/r.1.0.mca",
		"world_nether/DIM-1/region/r.0.0.mca",
		"world_the_end/DIM1/region/r.0.0.mca",
	}
	for _, player := range paperPlayers {
		names = append(names,
			"world/playerdata/"+player.uuid+".dat",
			"world/advancements/"+player.uuid+".json",
			"world/stats/"+player.uuid+".json",
		)
	}
	return names
}

func paperFileNames(root *os.Root) ([]string, error) {
	var names []string
	collect := func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("link in Paper world")
		}
		if !paperDataPath(path) {
			return nil
		}
		if len(names) >= maxPaperFiles {
			return errors.New("too many Paper world files")
		}
		names = append(names, path)
		return nil
	}
	for _, dir := range runtime.PaperWorldRoots() {
		if err := fs.WalkDir(root.FS(), dir, collect); err != nil {
			return nil, err
		}
	}
	slices.Sort(names)
	for _, required := range requiredPaperFiles() {
		if _, found := slices.BinarySearch(names, required); !found {
			return nil, fmt.Errorf("missing Paper world file %s", required)
		}
	}
	return names, nil
}

// The test-only object contains a count, then ordered name and data fields.
// Reuse the same bounded snapshotter after extraction to verify every byte.
func capturePaperWorld(dir string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	names, err := paperFileNames(root)
	if err != nil {
		return nil, err
	}
	data := binary.BigEndian.AppendUint32(nil, uint32(len(names)))
	for _, name := range names {
		file, err := readPaperFile(root, name, runtime.PaperWorldLimit-len(data)-6-len(name))
		if err != nil {
			return nil, fmt.Errorf("capture %s: %w", name, err)
		}
		data = binary.BigEndian.AppendUint16(data, uint16(len(name)))
		data = binary.BigEndian.AppendUint32(data, uint32(len(file)))
		data = append(data, name...)
		data = append(data, file...)
	}
	return data, nil
}

func readPaperFile(root *os.Root, name string, limit int) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > int64(limit) {
		return nil, errors.New("invalid Paper world file")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != info.Size() {
		return nil, errors.New("Paper world changed during capture")
	}
	return data, nil
}

func paperFileCount(data []byte) (uint32, error) {
	if len(data) > runtime.PaperWorldLimit {
		return 0, errors.New("Paper world exceeds fixture limit")
	}
	if len(data) < 4 {
		return 0, errors.New("missing Paper world header")
	}
	n := binary.BigEndian.Uint32(data)
	if n == 0 || n > maxPaperFiles {
		return 0, errors.New("invalid Paper world file count")
	}
	return n, nil
}

func decodePaperWorld(data []byte) (map[string][]byte, error) {
	n, err := paperFileCount(data)
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte, n)
	r := bytes.NewBuffer(data[4:])
	previous := ""
	for range n {
		name, file, err := nextPaperFile(r)
		if err != nil {
			return nil, err
		}
		if name <= previous {
			return nil, errors.New("duplicate or unordered Paper world file")
		}
		previous = name
		files[name] = file
	}
	if r.Len() != 0 {
		return nil, errors.New("unexpected trailing Paper world data")
	}
	for _, required := range requiredPaperFiles() {
		if _, ok := files[required]; !ok {
			return nil, fmt.Errorf("missing Paper world file %s", required)
		}
	}
	return files, nil
}

func nextPaperFile(r *bytes.Buffer) (string, []byte, error) {
	header := r.Next(6)
	if len(header) != 6 {
		return "", nil, errors.New("truncated Paper world entry")
	}
	length := int(binary.BigEndian.Uint16(header))
	size := binary.BigEndian.Uint32(header[2:])
	if length > maxPaperPath || length > r.Len() {
		return "", nil, errors.New("invalid Paper world path length")
	}
	name := string(r.Next(length))
	if !paperDataPath(name) {
		return "", nil, errors.New("disallowed Paper world path")
	}
	if size == 0 || size > uint32(r.Len()) {
		return "", nil, errors.New("invalid Paper world file size")
	}
	return name, r.Next(int(size)), nil
}

func stagePaperWorld(t *testing.T, dir string, data []byte) {
	t.Helper()
	files, err := decodePaperWorld(data)
	if err != nil {
		t.Fatal(err)
	}
	for name, file := range files {
		putPaperFile(t, dir, name, file)
	}
	staged, err := capturePaperWorld(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, staged) {
		t.Fatal("staged Paper files differ from verified snapshot")
	}
	t.Logf("verified %d Paper world files before startup (%d bytes)", len(files), len(data))
}
