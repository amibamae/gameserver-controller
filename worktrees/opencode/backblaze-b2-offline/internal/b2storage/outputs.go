package b2storage

import (
	"encoding/json"
)

// putOutput is the response for an object upload. It echoes back the target
// object reference and size, and reports outcome with stream type.
type putOutput struct {
	ObjectRef  objectTarget
	SizeBytes  int64
	ETag       string
	Outcome    string
	StreamType string
}

func (p *putOutput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ObjectRef objectTarget `json:"object_ref,omitempty"`
		SizeBytes int64        `json:"size_bytes"`
		ETag      string       `json:"etag,omitempty"`
		Outcome   string       `json:"outcome"`
	}{
		ObjectRef: p.ObjectRef,
		SizeBytes: p.SizeBytes,
		ETag:      p.ETag,
	})
}

// getOutput is the response for an object fetch. It echoes back the fetched
// version and metadata including checksum if expected and matched.
type getOutput struct {
	ObjectRef  objectReference
	SizeBytes  int64
	ETag       string
	VersionID  string
	SHA256     string
	Outcome    string
	StreamType string
}

func (g *getOutput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ObjectRef objectReference `json:"object_ref,omitempty"`
		SizeBytes int64           `json:"size_bytes"`
		ETag      string          `json:"etag,omitempty"`
		VersionID string          `json:"version_id,omitempty"`
		SHA256    string          `json:"sha256,omitempty"`
	}{
		ObjectRef: g.ObjectRef,
		SizeBytes: g.SizeBytes,
		ETag:      g.ETag,
		VersionID: g.VersionID,
		SHA256:    g.SHA256,
	})
}

// headOutput is the response for a HEAD request (metadata only).
type headOutput struct {
	ObjectRef  objectReference
	ETag       string
	VersionID  string
	SizeBytes  int64
	SHA256     string
	Outcome    string
	StreamType string
}

func (h *headOutput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ObjectRef objectReference `json:"object_ref,omitempty"`
		ETag      string          `json:"etag,omitempty"`
		VersionID string          `json:"version_id,omitempty"`
		SizeBytes int64           `json:"size_bytes"`
		SHA256    string          `json:"sha256,omitempty"`
	}{
		ObjectRef: h.ObjectRef,
		ETag:      h.ETag,
		VersionID: h.VersionID,
		SizeBytes: h.SizeBytes,
		SHA256:    h.SHA256,
	})
}

// listOutput is the response for listing objects under a prefix with pagination.
type listOutput struct {
	Prefix     string
	Objects    []listObjectEntry
	NextMarker *string
	Outcome    string
}

func (l *listOutput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Prefix     string            `json:"prefix,omitempty"`
		Objects    []listObjectEntry `json:"objects"`
		NextMarker *string           `json:"next_marker,omitempty"`
	}{
		Prefix:     l.Prefix,
		Objects:    l.Objects,
		NextMarker: l.NextMarker,
	})
}

// copyOutput echoes back the target object reference after same-bucket copy.
type copyOutput struct {
	ObjectRef objectTarget
	SHA256    string
	VersionID string
	Outcome   string
}

func (c *copyOutput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ObjectRef objectTarget `json:"object_ref,omitempty"`
		SHA256    string       `json:"sha256,omitempty"`
		VersionID string       `json:"version_id,omitempty"`
	}{
		ObjectRef: c.ObjectRef,
		SHA256:    c.SHA256,
	})
}

// deleteOutput reports whether deletion succeeded or returned idempotently.
type deleteOutput struct {
	ObjectRef objectTarget
	Deleted   bool
	Outcome   string
}

func (d *deleteOutput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ObjectRef objectTarget `json:"object_ref,omitempty"`
		Deleted   bool         `json:"deleted"`
	}{
		ObjectRef: d.ObjectRef,
		Deleted:   d.Deleted,
	})
}

// inspectVersioningOutput contains bucket-level versioning status.
type inspectVersioningOutput struct {
	BucketName string
	Versioned  bool
	Outcome    string
}

func (v *inspectVersioningOutput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		BucketName string `json:"bucket_name,omitempty"`
		Versioned  bool   `json:"versioned"`
	}{
		BucketName: v.BucketName,
		Versioned:  v.Versioned,
	})
}

// inspectRetentionOutput returns retention mode for an object.
type inspectRetentionOutput struct {
	ObjectRef     objectReference
	RetentionMode string
	OutageMode    bool
	Outcome       string
}

func (r *inspectRetentionOutput) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ObjectRef     map[string]string `json:"object_ref,omitempty"`
		RetentionMode string            `json:"retention_mode"`
	}{
		ObjectRef:     r.ObjectRef.Reference(),
		RetentionMode: r.RetentionMode,
	})
}
