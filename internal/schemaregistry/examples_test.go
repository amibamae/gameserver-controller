package schemaregistry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const (
	examplesDir        = "../../protocol/examples"
	examplesIndexName  = "index.json"
	requestContextID   = "urn:gameserver-controller:0.21.0-draft:common:request-context"
	invokeRequestFile  = "adapter-invoke-request.json"
	deadlineFieldLabel = "deadline"
)

type exampleIndexEntry struct {
	Path     string `json:"path"`
	SchemaID string `json:"schema_id"`
}

func readExampleIndexEntries(t *testing.T) []exampleIndexEntry {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(examplesDir, examplesIndexName))
	if err != nil {
		t.Fatalf("read example index: %v", err)
	}
	var index struct {
		Examples []exampleIndexEntry `json:"examples"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatalf("decode example index: %v", err)
	}
	return index.Examples
}

func loadRegistry(t *testing.T) *Registry {
	t.Helper()
	registry, err := Load()
	if err != nil {
		t.Fatalf("load embedded registry: %v", err)
	}
	return registry
}

// TestPublishedExamplesValidateThroughRegistry validates every published
// example through the runtime registry and mirrors the protocol-check rule
// that each example file is listed exactly once.
func TestPublishedExamplesValidateThroughRegistry(t *testing.T) {
	registry := loadRegistry(t)
	entries := readExampleIndexEntries(t)
	if len(entries) == 0 {
		t.Fatal("example index is empty")
	}
	listed := map[string]int{}
	for _, entry := range entries {
		listed[entry.Path]++
		data, err := os.ReadFile(filepath.Join(examplesDir, entry.Path))
		if err != nil {
			t.Errorf("example %s: read: %v", entry.Path, err)
			continue
		}
		if err := registry.ValidateJSON(entry.SchemaID, data); err != nil {
			t.Errorf("example %s does not validate against %s: %v", entry.Path, entry.SchemaID, err)
		}
	}
	assertExampleInventory(t, listed, len(entries))
}

func assertExampleInventory(t *testing.T, listed map[string]int, entryCount int) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(examplesDir, "*.json"))
	if err != nil {
		t.Fatalf("glob examples: %v", err)
	}
	var actual []string
	for _, file := range files {
		if name := filepath.Base(file); name != examplesIndexName {
			actual = append(actual, name)
		}
	}
	sort.Strings(actual)
	for _, name := range actual {
		if listed[name] != 1 {
			t.Errorf("example file %s is listed %d times in %s, want exactly 1", name, listed[name], examplesIndexName)
		}
	}
	if len(actual) != entryCount || len(listed) != entryCount {
		t.Errorf("example files = %d, index entries = %d, distinct paths = %d; all must match", len(actual), entryCount, len(listed))
	}
	t.Logf("validated %d published examples through the runtime registry", entryCount)
}

// publishedRequestContext returns the request_context object of the published
// adapter invoke example, which is a valid request-context document.
func publishedRequestContext(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(examplesDir, invokeRequestFile))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Params struct {
			RequestContext map[string]any `json:"request_context"`
		} `json:"params"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Params.RequestContext[deadlineFieldLabel] == nil {
		t.Fatalf("%s has no request_context.%s", invokeRequestFile, deadlineFieldLabel)
	}
	return doc.Params.RequestContext
}

func validateDeadline(t *testing.T, registry *Registry, base map[string]any, deadline string) error {
	t.Helper()
	candidate := make(map[string]any, len(base))
	for key, value := range base {
		candidate[key] = value
	}
	candidate[deadlineFieldLabel] = deadline
	data, err := json.Marshal(candidate)
	if err != nil {
		t.Fatal(err)
	}
	return registry.ValidateJSON(requestContextID, data)
}

// TestDateTimeFormatAssertedByRegistry proves the runtime registry asserts the
// date-time format on request_context.deadline (protocol/common-types.md
// section 3.1: RFC 3339 with an explicit UTC offset; local timestamps MUST be
// rejected; protocol/schemas/README.md:16 requires format assertion).
func TestDateTimeFormatAssertedByRegistry(t *testing.T) {
	registry := loadRegistry(t)
	base := publishedRequestContext(t)
	if err := validateDeadline(t, registry, base, base[deadlineFieldLabel].(string)); err != nil {
		t.Fatalf("unmutated published request_context rejected: %v", err)
	}
	rejected := map[string]string{
		"date only":         "2026-11-05",
		"no offset":         "2026-11-05T23:00:00",
		"invalid month":     "2026-13-01T00:00:00Z",
		"free text":         "tomorrow at noon",
		"empty":             "",
		"space separator":   "2026-11-05 23:00:00Z",
		"hour out of range": "2026-11-05T25:00:00Z",
	}
	for name, value := range rejected {
		t.Run("rejects "+name, func(t *testing.T) {
			err := validateDeadline(t, registry, base, value)
			if err == nil {
				t.Fatalf("deadline %q was accepted", value)
			}
			if !strings.Contains(err.Error(), "/deadline") || !strings.Contains(err.Error(), "date-time") {
				t.Fatalf("error does not name the deadline date-time failure: %v", err)
			}
		})
	}
}

// TestDateTimeNonZuluOffsetAcceptedByRegistry pins current behaviour: JSON
// Schema date-time permits numeric offsets, and common-types.md section 3.1
// only requires an explicit offset on input (UTC normalization applies to
// protocol-generated timestamps), so the registry accepts them.
func TestDateTimeNonZuluOffsetAcceptedByRegistry(t *testing.T) {
	registry := loadRegistry(t)
	base := publishedRequestContext(t)
	if err := validateDeadline(t, registry, base, "2026-11-05T23:00:00+02:00"); err != nil {
		t.Fatalf("non-UTC offset is now rejected, pin needs review: %v", err)
	}
}
