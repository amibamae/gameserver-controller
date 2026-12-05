package main

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// Restore archive-entry safety (requirement L140; security.md section 6,
// adapters/games.md section 7, adapters/storage.md section 7). Restore rejects
// path traversal, absolute paths, unsafe symbolic links, hard-link escapes,
// device nodes and entries outside the approved data root, and never follows
// an archive-supplied link. Entries are checked in archive order because a
// link entry changes what later entries may do; any rejected entry makes the
// whole restore invalid.

const (
	archiveReasonAbsolute     = "absolute_path"
	archiveReasonTraversal    = "path_traversal"
	archiveReasonOutsideRoot  = "outside_data_root"
	archiveReasonThroughLink  = "link_traversal"
	archiveReasonUnsafeLink   = "unsafe_symbolic_link"
	archiveReasonHardLink     = "hard_link_escape"
	archiveReasonDeviceNode   = "device_node"
	archiveReasonUnsupported  = "unsupported_entry_type"
	archiveEntryRegularFile   = "file"
	archiveEntryDirectory     = "directory"
	archiveEntrySymbolicLink  = "symlink"
	archiveEntryHardLink      = "hardlink"
	archiveEntryCharDevice    = "char_device"
	archiveEntryBlockDevice   = "block_device"
	archiveRootRequiredErrMsg = "approved_data_root must be a non-empty relative path"
)

// archiveEntry is one member of a restore archive as the fixture lists it.
type archiveEntry struct {
	id, name, kind, target string
}

// archiveScan carries what earlier entries of one archive established.
type archiveScan struct {
	root  string
	links map[string]bool // every symlink entry, accepted or not
	files map[string]bool // accepted regular files
}

func evaluateRestoreArchiveEntrySafety(fixture map[string]any) (map[string]any, error) {
	results := make([]any, 0)
	for _, raw := range arrayValue(asObject(fixture["input"]), "archives") {
		result, err := evaluateRestoreArchive(asObject(raw))
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return map[string]any{"archives": results}, nil
}

func evaluateRestoreArchive(archive map[string]any) (map[string]any, error) {
	archiveID := stringValue(archive, "archive_id")
	if archiveID == "" {
		return nil, errors.New("restore archive fixture needs an archive_id")
	}
	root := stringValue(archive, "approved_data_root")
	if !archiveRootUsable(root) {
		return nil, fmt.Errorf("%s: %s", archiveID, archiveRootRequiredErrMsg)
	}
	scan := &archiveScan{root: root, links: map[string]bool{}, files: map[string]bool{}}
	rejected := make([]any, 0)
	for _, raw := range arrayValue(archive, "entries") {
		entry, err := decodeArchiveEntry(archiveID, asObject(raw))
		if err != nil {
			return nil, err
		}
		if reason := scan.check(entry); reason != "" {
			rejected = append(rejected, map[string]any{"entry_id": entry.id, "reason": reason})
		}
	}
	return map[string]any{"archive_id": archiveID, "valid_restore": len(rejected) == 0, "rejected_entries": rejected}, nil
}

func decodeArchiveEntry(archiveID string, raw map[string]any) (archiveEntry, error) {
	entry := archiveEntry{
		id: stringValue(raw, "entry_id"), name: stringValue(raw, "path"),
		kind: stringValue(raw, "type"), target: stringValue(raw, "link_target"),
	}
	if entry.id == "" || entry.name == "" || entry.kind == "" {
		return archiveEntry{}, fmt.Errorf("%s: every archive entry needs entry_id, path and type", archiveID)
	}
	return entry, nil
}

// archiveRootUsable reports whether the approved root is a clean relative
// directory name inside the restore target.
func archiveRootUsable(root string) bool {
	if root == "" || archivePathAbsolute(root) {
		return false
	}
	return path.Clean(root) == root && root != "." && !archivePathEscapes(root)
}

// check returns the rejection reason for entry, or "" when it is safe. It
// records link and file entries for the entries that follow.
func (s *archiveScan) check(entry archiveEntry) string {
	if reason := s.checkName(entry.name); reason != "" {
		s.remember(entry, false)
		return reason
	}
	reason := s.checkKind(entry)
	s.remember(entry, reason == "")
	return reason
}

// checkName applies the path rules every entry type shares.
func (s *archiveScan) checkName(name string) string {
	if archivePathAbsolute(name) {
		return archiveReasonAbsolute
	}
	if archivePathEscapes(name) {
		return archiveReasonTraversal
	}
	clean := path.Clean(name)
	if !s.insideRoot(clean) {
		return archiveReasonOutsideRoot
	}
	if s.throughLink(clean) {
		return archiveReasonThroughLink
	}
	return ""
}

func (s *archiveScan) checkKind(entry archiveEntry) string {
	switch entry.kind {
	case archiveEntryRegularFile, archiveEntryDirectory:
		return ""
	case archiveEntrySymbolicLink:
		return s.checkSymlink(entry)
	case archiveEntryHardLink:
		return s.checkHardLink(entry)
	case archiveEntryCharDevice, archiveEntryBlockDevice:
		return archiveReasonDeviceNode
	}
	return archiveReasonUnsupported
}

// checkSymlink accepts only a relative target that resolves, from the link's
// own directory, inside the approved root.
func (s *archiveScan) checkSymlink(entry archiveEntry) string {
	if entry.target == "" || archivePathAbsolute(entry.target) {
		return archiveReasonUnsafeLink
	}
	resolved := path.Join(path.Dir(path.Clean(entry.name)), entry.target)
	if archivePathEscapes(resolved) || !s.insideRoot(resolved) {
		return archiveReasonUnsafeLink
	}
	return ""
}

// checkHardLink accepts only a link to a regular file this archive already
// extracted inside the approved root. Hard-link targets are archive paths.
func (s *archiveScan) checkHardLink(entry archiveEntry) string {
	if entry.target == "" || archivePathAbsolute(entry.target) || archivePathEscapes(entry.target) {
		return archiveReasonHardLink
	}
	if !s.files[path.Clean(entry.target)] {
		return archiveReasonHardLink
	}
	return ""
}

func (s *archiveScan) remember(entry archiveEntry, accepted bool) {
	clean := path.Clean(entry.name)
	if entry.kind == archiveEntrySymbolicLink {
		s.links[clean] = true
	}
	if accepted && entry.kind == archiveEntryRegularFile {
		s.files[clean] = true
	}
}

func (s *archiveScan) insideRoot(clean string) bool {
	return clean == s.root || strings.HasPrefix(clean, s.root+"/")
}

// throughLink reports whether a parent directory of clean is a symlink entry,
// so extracting it would follow an archive-supplied link.
func (s *archiveScan) throughLink(clean string) bool {
	for parent := path.Dir(clean); parent != "." && parent != "/"; parent = path.Dir(parent) {
		if s.links[parent] {
			return true
		}
	}
	return false
}

// archivePathAbsolute reports a POSIX absolute path or a Windows drive path.
func archivePathAbsolute(name string) bool {
	if strings.HasPrefix(name, "/") {
		return true
	}
	return len(name) >= 2 && name[1] == ':' && archiveDriveLetter(name[0])
}

func archiveDriveLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// archivePathEscapes reports whether lexically cleaning a relative path
// leaves it above its starting directory.
func archivePathEscapes(name string) bool {
	clean := path.Clean(name)
	return clean == ".." || strings.HasPrefix(clean, "../")
}

func init() {
	registerEvaluator(withoutPackage(evaluateRestoreArchiveEntrySafety), "security.restore.archive-entry-safety")
}
