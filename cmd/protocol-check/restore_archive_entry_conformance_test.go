package main

import (
	"reflect"
	"testing"
)

func archiveFixture(root string, entries ...map[string]any) map[string]any {
	list := make([]any, 0, len(entries))
	for _, entry := range entries {
		list = append(list, entry)
	}
	return map[string]any{"input": map[string]any{"archives": []any{
		map[string]any{"archive_id": "a", "approved_data_root": root, "entries": list},
	}}}
}

func archiveMember(id, name, kind, target string) map[string]any {
	entry := map[string]any{"entry_id": id, "path": name, "type": kind}
	if target != "" {
		entry["link_target"] = target
	}
	return entry
}

func onlyArchiveResult(t *testing.T, fixture map[string]any) map[string]any {
	t.Helper()
	got, err := evaluateRestoreArchiveEntrySafety(fixture)
	if err != nil {
		t.Fatal(err)
	}
	archives := got["archives"].([]any)
	if len(archives) != 1 {
		t.Fatalf("archives = %#v, want one", archives)
	}
	return archives[0].(map[string]any)
}

func TestRestoreArchiveEntryReasons(t *testing.T) {
	tests := []struct {
		name    string
		entries []map[string]any
		want    []any
	}{
		{"regular files and directories inside the root", []map[string]any{
			archiveMember("d", "world/", "directory", ""), archiveMember("f", "world/level.dat", "file", ""),
		}, []any{}},
		{"a parent step that stays inside the root", []map[string]any{
			archiveMember("f", "world/region/../level.dat", "file", ""),
		}, []any{}},
		{"lower-case drive path", []map[string]any{archiveMember("x", "c:/evil", "file", "")},
			[]any{map[string]any{"entry_id": "x", "reason": "absolute_path"}}},
		{"bare parent", []map[string]any{archiveMember("x", "..", "directory", "")},
			[]any{map[string]any{"entry_id": "x", "reason": "path_traversal"}}},
		{"the archive's current directory", []map[string]any{archiveMember("x", "./", "directory", "")},
			[]any{map[string]any{"entry_id": "x", "reason": "outside_data_root"}}},
		{"symlink without a target", []map[string]any{archiveMember("x", "world/l", "symlink", "")},
			[]any{map[string]any{"entry_id": "x", "reason": "unsafe_symbolic_link"}}},
		{"symlink resolving to a sibling of the root", []map[string]any{archiveMember("x", "world/l", "symlink", "../plugins")},
			[]any{map[string]any{"entry_id": "x", "reason": "unsafe_symbolic_link"}}},
		{"symlink with a drive target", []map[string]any{archiveMember("x", "world/l", "symlink", "D:/data")},
			[]any{map[string]any{"entry_id": "x", "reason": "unsafe_symbolic_link"}}},
		{"hard link to a file the archive has not extracted", []map[string]any{archiveMember("x", "world/h", "hardlink", "world/level.dat")},
			[]any{map[string]any{"entry_id": "x", "reason": "hard_link_escape"}}},
		{"hard link without a target", []map[string]any{archiveMember("x", "world/h", "hardlink", "")},
			[]any{map[string]any{"entry_id": "x", "reason": "hard_link_escape"}}},
		{"hard link to a rejected file", []map[string]any{
			archiveMember("bad", "plugins/x", "file", ""), archiveMember("x", "world/h", "hardlink", "plugins/x"),
		}, []any{
			map[string]any{"entry_id": "bad", "reason": "outside_data_root"},
			map[string]any{"entry_id": "x", "reason": "hard_link_escape"},
		}},
		{"named pipe", []map[string]any{archiveMember("x", "world/p", "fifo", "")},
			[]any{map[string]any{"entry_id": "x", "reason": "unsupported_entry_type"}}},
		{"a file below a link nested deeper", []map[string]any{
			archiveMember("l", "world/a", "symlink", "b"), archiveMember("x", "world/a/c/d.dat", "file", ""),
		}, []any{map[string]any{"entry_id": "x", "reason": "link_traversal"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := onlyArchiveResult(t, archiveFixture("world", test.entries...))
			want := map[string]any{"archive_id": "a", "valid_restore": len(test.want) == 0, "rejected_entries": test.want}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("result = %#v, want %#v", got, want)
			}
		})
	}
}

// A rejected entry whose path names a symlink still marks that path, so a
// later entry cannot write through it.
func TestRestoreArchiveRemembersRejectedLinks(t *testing.T) {
	got := onlyArchiveResult(t, archiveFixture("world",
		archiveMember("l", "world/../world/l", "symlink", "/tmp"),
		archiveMember("x", "world/l/p", "file", ""),
	))
	rejected := got["rejected_entries"].([]any)
	want := []any{
		map[string]any{"entry_id": "l", "reason": "unsafe_symbolic_link"},
		map[string]any{"entry_id": "x", "reason": "link_traversal"},
	}
	if !reflect.DeepEqual(rejected, want) {
		t.Fatalf("rejected = %#v, want %#v", rejected, want)
	}
}

func TestRestoreArchiveFixtureErrors(t *testing.T) {
	tests := []struct {
		name    string
		fixture map[string]any
		want    string
	}{
		{"missing archive ID", map[string]any{"input": map[string]any{"archives": []any{map[string]any{"approved_data_root": "world"}}}},
			"restore archive fixture needs an archive_id"},
		{"empty root", archiveFixture(""), "a: approved_data_root must be a non-empty relative path"},
		{"absolute root", archiveFixture("/srv/world"), "a: approved_data_root must be a non-empty relative path"},
		{"unclean root", archiveFixture("world/"), "a: approved_data_root must be a non-empty relative path"},
		{"current-directory root", archiveFixture("."), "a: approved_data_root must be a non-empty relative path"},
		{"escaping root", archiveFixture("../world"), "a: approved_data_root must be a non-empty relative path"},
		{"entry without a type", archiveFixture("world", map[string]any{"entry_id": "x", "path": "world/x"}),
			"a: every archive entry needs entry_id, path and type"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := evaluateRestoreArchiveEntrySafety(test.fixture)
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}
