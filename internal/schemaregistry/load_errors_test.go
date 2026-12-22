package schemaregistry

import (
	"testing"
	"testing/fstest"
)

func TestLoadFromFSPreservesValidationOrder(t *testing.T) {
	const indexPrefix = `{"protocol_version":"test","json_schema_dialect":"https://json-schema.org/draft/2020-12/schema","schemas":[`
	const entry = `{"path":"a.schema.json","id":"urn:test:a"}`
	const schema = `{"$schema":"https://json-schema.org/draft/2020-12/schema","$id":"urn:test:a","$ref":"urn:test:missing"}`
	for _, test := range []struct {
		name, entries, extraFile, want string
	}{
		{"duplicate path before conflicting ID", entry + `,{"path":"a.schema.json","id":"urn:test:other"}`, "",
			`duplicate schema path "a.schema.json"`},
		{"schema metadata before duplicate ID", entry + `,{"path":"b.schema.json","id":"urn:test:a"}`, `{}`,
			`schema "b.schema.json" has an ID or dialect that does not match the index`},
		{"inventory before unresolved reference", entry, `{}`,
			`schema file "b.schema.json" is absent from index.json`},
		{"duplicate member before inventory", entry + `,{"path":"b.schema.json","id":"urn:test:b"}`, `{"$id":"urn:test:b","$id":"urn:test:b"}`,
			`decode schema "b.schema.json": duplicate JSON object property: "$id"`},
		{"non-object schema", entry + `,{"path":"b.schema.json","id":"urn:test:b"}`, `[]`,
			`decode schema "b.schema.json": json: cannot unmarshal array into Go value of type map[string]interface {}`},
		{"indexed file that does not exist", entry + `,{"path":"b.schema.json","id":"urn:test:b"}`, "",
			`read schema "b.schema.json": open b.schema.json: file does not exist`},
		{"unresolved reference", entry, "",
			`schema "urn:test:a" has an unresolved local reference "urn:test:missing"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := fstest.MapFS{
				"index.json":    {Data: []byte(indexPrefix + test.entries + `]}`)},
				"a.schema.json": {Data: []byte(schema)},
			}
			if test.extraFile != "" {
				root["b.schema.json"] = &fstest.MapFile{Data: []byte(test.extraFile)}
			}
			if _, err := LoadFromFS(root); err == nil || err.Error() != test.want {
				t.Fatalf("LoadFromFS error = %v, want %q", err, test.want)
			}
		})
	}
}

// TestLoadFromFSRefusesUnusableReferences pins the refusal of each $ref that
// the local registry cannot serve, at any depth of a schema.
func TestLoadFromFSRefusesUnusableReferences(t *testing.T) {
	const index = `{"protocol_version":"test","json_schema_dialect":"https://json-schema.org/draft/2020-12/schema","schemas":[{"path":"a.schema.json","id":"urn:test:a"}]}`
	const prefix = `{"$schema":"https://json-schema.org/draft/2020-12/schema","$id":"urn:test:a",`
	for _, test := range []struct{ name, members, want string }{
		{"non-string reference", `"$ref":1}`, `schema "urn:test:a" has a non-string $ref`},
		{"non-local reference in an object", `"properties":{"x":{"$ref":"https://example.com/x#/y"}}}`,
			`schema "urn:test:a" references a non-local resource "https://example.com/x#/y"`},
		{"unresolved reference in an array", `"allOf":[{"type":"object"},{"$ref":"urn:test:missing#/y"}]}`,
			`schema "urn:test:a" has an unresolved local reference "urn:test:missing#/y"`},
		{"same-document and registered references", `"$defs":{"y":{"type":"string"}},"anyOf":[{"$ref":"#/$defs/y"},{"$ref":"urn:test:a#/$defs/y"}]}`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := LoadFromFS(fstest.MapFS{
				"index.json":    {Data: []byte(index)},
				"a.schema.json": {Data: []byte(prefix + test.members)},
			})
			if got := errorText(err); got != test.want {
				t.Fatalf("LoadFromFS error = %q, want %q", got, test.want)
			}
		})
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
