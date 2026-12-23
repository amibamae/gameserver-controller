# Backblaze B2 Storage Qualification Package

## Purpose

This package qualifies **Backblaze B2** as an optional storage provider for the controller by reusing the existing Wasabi S3-compatible adapter architecture.

## Conformance Approach

- **Offline Testing**: All tests use scripted responses and fakes - no live credentials, no production resources
- **Protocol 1.0.0**: No modifications to the protocol registry; uses existing JSON Schema contracts
- **Versioned Objects**: B2 buckets are versioned by default; GET supports explicit `versionId` per Backblaze API

## Architecture Compatibility

The B2 adapter:
- Implements the same `Adapter` interface as Wasabi (`internal/wasabistorage/adapter.go`)
- Uses the same AWS S3 client SDK with Backblaze's S3-compatible endpoint
- Follows identical credential resolution patterns via systemd references
- Adheres to the same bounded-transfer contract and validation rules

## Key Differences from Wasabi

| Feature | Wasabi | Backblaze B2 |
|---------|--------|---------------|
| Versioning | Enabled by default | Enabled by default (buckets) + object versions |
| GET semantics | Standard S3 get-object | Standard S3-compatible with `versionId` support |
| Delete semantics | DeleteObject without version deletes latest | Requires explicit `versionId` for versioned delete |
| Endpoint | Custom endpoint configuration | Standard B2 S3-compatible endpoint or custom |

## Testing Strategy

See [`offline_test.go`](offline_test.go) for offline conformance tests:
- Exact-version reads succeed when `versionId` matches
- Wrong-version requests return 404 / NoSuchVersion
- SHA256 checksum verification works correctly

## Files

- `adapter.go` - Core adapter implementation with S3 client factory
- `object_get.go` - GET object with versioning support
- `object_head.go` - HEAD object metadata inspection
- `object_put.go` - PUT object with verification (stub for offline testing)
- `object_list.go` - LIST objects bounded pagination
- `object_delete.go` - Delete object by version ID
- `object_copy.go` - Copy object within bucket
- `operations_inspect.go` - Versioning and retention inspection
- `offline_test.go` - Offline conformance test suite

## License

Internal controller qualification work. Not for production use without additional review.
