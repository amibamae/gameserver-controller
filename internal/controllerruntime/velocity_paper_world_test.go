package controllerruntime_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	runtime "github.com/amibamae/gameserver-controller/internal/controllerruntime"
)

// The offline fixture has exactly three length-prefixed fields. No extracted
// name, link, mode, executable or launch setting comes from the backup.
var paperWorldFiles = [...]string{
	"world/level.dat",
	"world/region/r.0.0.mca",
	"world/playerdata/2f119bfe-a6bb-3983-8c44-17ec4196e6b4.dat", // OfflinePlayer:First
}

func capturePaperWorld(dir string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var data []byte
	for _, name := range paperWorldFiles {
		file, err := readPaperFile(root, name, runtime.PaperWorldLimit-len(data)-4)
		if err != nil {
			return nil, fmt.Errorf("capture %s: %w", name, err)
		}
		data = binary.BigEndian.AppendUint32(data, uint32(len(file)))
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

// Validate the complete layout before writing anything into a fresh directory.
func decodePaperWorld(data []byte) ([][]byte, error) {
	if len(data) > runtime.PaperWorldLimit {
		return nil, errors.New("Paper world exceeds fixture limit")
	}
	files := make([][]byte, len(paperWorldFiles))
	for i, name := range paperWorldFiles {
		if len(data) < 4 {
			return nil, fmt.Errorf("missing Paper world file %s", name)
		}
		size := binary.BigEndian.Uint32(data)
		data = data[4:]
		if size == 0 || size > uint32(len(data)) {
			return nil, fmt.Errorf("invalid Paper world file %s", name)
		}
		files[i], data = data[:size], data[size:]
	}
	if len(data) != 0 {
		return nil, errors.New("unexpected trailing Paper world data")
	}
	return files, nil
}

func stagePaperWorld(t *testing.T, dir string, data []byte) {
	t.Helper()
	files, err := decodePaperWorld(data)
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range paperWorldFiles {
		putPaperFile(t, dir, name, files[i])
	}
}

func TestPaperWorldRoundTrip(t *testing.T) {
	seed, restored := t.TempDir(), t.TempDir()
	for i, name := range paperWorldFiles {
		putPaperFile(t, seed, name, []byte{0xff, 0, byte(i)})
	}
	putPaperFile(t, seed, "world/plugins/untrusted.jar", []byte("ignored"))
	putPaperFile(t, seed, "world/playerdata/other.dat", []byte("ignored"))
	data, err := capturePaperWorld(seed)
	if err != nil {
		t.Fatal(err)
	}
	stagePaperWorld(t, restored, data)
	for i, name := range paperWorldFiles {
		got, err := os.ReadFile(filepath.Join(restored, name))
		if err != nil || !bytes.Equal(got, []byte{0xff, 0, byte(i)}) {
			t.Fatalf("wrong restored file %s: %v", name, err)
		}
	}
	for _, name := range []string{"world/plugins/untrusted.jar", "world/playerdata/other.dat"} {
		if _, err := os.Stat(filepath.Join(restored, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected restored path %s: %v", name, err)
		}
	}
}

func TestPaperWorldRequiresAllFiles(t *testing.T) {
	for _, missing := range paperWorldFiles {
		dir := t.TempDir()
		for _, name := range paperWorldFiles {
			if name != missing {
				putPaperFile(t, dir, name, []byte("saved"))
			}
		}
		if _, err := capturePaperWorld(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing %s: %v", missing, err)
		}
		putPaperFile(t, dir, missing, nil)
		if _, err := capturePaperWorld(dir); err == nil || err.Error() != "capture "+missing+": invalid Paper world file" {
			t.Fatalf("empty %s: %v", missing, err)
		}
	}
}

func TestPaperWorldRejectsMalformedData(t *testing.T) {
	one := []byte{0, 0, 0, 1, 42}
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"oversized", make([]byte, runtime.PaperWorldLimit+1), "Paper world exceeds fixture limit"},
		{"empty level", make([]byte, 4), "invalid Paper world file world/level.dat"},
		{"missing region", one, "missing Paper world file world/region/r.0.0.mca"},
		{"truncated player", bytes.Repeat(one, 3)[:14], "invalid Paper world file " + paperWorldFiles[2]},
		{"extra file", bytes.Repeat(one, 4), "unexpected trailing Paper world data"},
	} {
		if _, err := decodePaperWorld(tc.data); err == nil || err.Error() != tc.want {
			t.Fatalf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}
