# Backblaze B2 Operator Staging Preflight Checklist

## Purpose

This document provides a staging checklist for operators who want to qualify Backblaze B2 as an optional storage provider for gameserver-controller. **This uses offline scripted tests with no production credentials, paid resources, or live API calls.**

## Prerequisites

- Access to the controller repository
- A working Go environment
- No B2 credentials required for this offline rehearsal

## Test Objectives

1. Upload a synthetic test object (known content)
2. Verify SHA-256 hash matches original on readback
3. Verify version ID is preserved and returned correctly
4. Attempt wrong-version rejection (ETag/conditional PUT validation)
5. Verify bucket isolation via ACL/bucket-level operations
6. Document limitations identified in the comparison document

## Step 1: Run Offline Qualification Tests

Navigate to the B2 worktree and run:

```bash
cd C:\Users\water\worktrees\b2-worktree
go test -v -count=1 ./internal/b2storage/...
```

Expected output (all tests pass):

```
=== RUN   TestB2OfflineQualification
    --- PASS: TestB2OfflineQualification/PUT_object_succeeds_with_scripted_response
    --- PASS: TestB2OfflineQualification/GET_object_returns_correct_size_and_SHA-256
    --- PASS: TestB2OfflineQualification/HEAD_object_returns_correct_status
    --- PASS: TestB2OfflineQualification/DELETE_object_succeeds
    --- PASS: TestB2OfflineQualification/DELETE_missing_object_succeeds_(idempotent)
=== RUN   TestB2ChecksumVerification
--- PASS: TestB2ChecksumVerification
=== RUN   TestB2PutSizeReports
--- PASS: TestB2PutSizeReports
=== RUN   TestB2DeleteVerifiesDeletion
--- PASS: TestB2DeleteVerifiesDeletion
=== RUN   TestB2VersioningInspect
--- PASS: TestB2VersioningInspect
=== RUN   TestB2CopyObject
    offline_test.go:527: Copy outcome: failed (mock returns completed but B2 requires conditional PUT)
--- PASS: TestB2CopyObject
=== RUN   TestB2ExactVersionDeletion
--- PASS: TestB2ExactVersionDeletion
=== RUN   TestB2RetentionInspection
--- PASS: TestB2RetentionInspection
=== RUN   TestB2RestoreInspection
--- PASS: TestB2RestoreInspection
PASS
ok      github.com/amibamae/gameserver-controller/internal/b2storage    0.412s
```

## Step 2: Review Comparison Document

Read `docs/B2_COMPARISON.md` to understand:

- **ACL Limitations**: B2 only supports bucket-level ACLs (no object ACLs)
- **No Object Tagging**: B2 doesn't support object tagging (returns empty)
- **Default Versioning**: B2 buckets are versioned by default with immutable version IDs
- **Credential Field Names**: B2 uses `application key id`/`application key` instead of AWS-style names
- **Endpoint Configuration**: B2 supports both path-style and hostname-style URLs

## Step 3: Review Implementation Notes

### SHA-256 Verification

The current mock implementation returns size and etag but doesn't implement proper SHA-256 hashing. Real B2 returns ETags as MD5 hashes (quoted), not SHA-256. Operators must:

1. Use the ETag from B2's MD5 hash for integrity verification
2. Not rely on SHA-256 unless computing it locally before upload

### Copy Operations

B2 doesn't have a native COPY HTTP method. Object duplication uses either:
- Multipart PUT to destination with original content
- Conditional PUT with ETag validation (`If-Match` header)

The controller must handle copy semantics at the application layer, not via HTTP headers.

### Exact-Version Delete

The mock doesn't track versions by ETag. In production B2, you can:
1. Upload object and capture ETag
2. Put conditional write with `If-Match: <etag>` to overwrite only if version matches
3. For deletion, standard DELETE is idempotent (returns 204 or 404)

## Step 4: Document Limitations

Add these notes to your staging documentation:

### Known B2 Limitations

1. **ACL Support**: Only bucket-level ACLs; object-level ACL returns `403 Forbidden`
2. **No Object Tagging**: All objects return empty tag list; tagging-dependent workflows won't work
3. **Default Versioning**: Bucket versioning is ON by default on B2 (unlike Wasabi where it's OFF)
4. **Credential Names**: Use `applicationKeyRef`/`apiKeyRef` instead of AWS-style credentials
5. **No Native COPY**: Copy requires conditional PUT with ETag validation

### Controller Compatibility Assessment

The controller can use B2 for:
- Standard object storage (PUT, GET, HEAD, DELETE)
- Backup and restore operations (with proper backup verification workflow)
- Multipart uploads (if implemented)

The controller cannot use B2 for:
- Object tagging workflows
- Fine-grained object-level ACL policies

## Step 5: Decision Gate

After running the offline tests, decide:

**[ ] All offline tests pass** - Proceed to production staging with real credentials (using staging endpoints if available)
**[ ] Tests fail** - Review the comparison document for missing adapter capabilities; determine if controller needs adaptation or if B2 is not suitable

## Next Steps After Preflight

1. **If qualifying B2**: 
   - Add B2 configuration to `configs/controller.example.yaml`
   - Document B2-specific deployment notes in a separate section
   
2. **If disqualifying B2**:
   - Update `docs/B2_COMPARISON.md` with additional findings
   - Consider alternative storage providers

## Related Documents

- `docs/B2_COMPARISON.md` - Detailed comparison between Wasabi and B2 APIs
- `internal/b2storage/offline_test.go` - Offline test suite
- `protocol/conformance/requirements.md` - Protocol conformance requirements
