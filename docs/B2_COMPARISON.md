# Backblaze B2 vs Wasabi S3-Compatible API Comparison

## Key Differences Identified

### 1. Bucket Naming and Path Structure
- **Wasabi**: Uses standard AWS bucket path style (`https://s3.wasabisys.com/bucket`)
- **B2**: Supports both path-style and hostname-style URLs:
  - `https://s3.<region>.backblazeb2.com`
  - `https://bucketname.s3.us-east-005.backblazeb2.com/bucketname`

### 2. ACL Support
- **Wasabi**: Full S3 ACL support with XML definitions (private, public-read, public-full, etc.)
- **B2**: Limited to "private" and "public-read" canned ACLs only at bucket level
- **Impact**: B2 returns `403 Forbidden` when object ACL differs from bucket ACL

### 3. Object Tagging
- **Wasabi**: Full tagging support (up to 100 tags per object)
- **B2**: Not supported - GET Object Tagging returns empty tags, x-amz-tagging header explicitly rejected on PUT/COPY operations
- **Impact**: Controllers relying on object metadata tagging will not work with B2

### 4. Versioning Behavior
- **Wasabi**: Optional versioning (controlled by bucket config, requires PutBucketVersioning)
- **B2**: Buckets are versioned by default with immutable version IDs
- **Impact**: B2 may retain more object versions in storage; controllers must handle this appropriately

### 5. Endpoint Configuration
- **Wasabi**: Standard `AccessKeyID`/`SecretAccessKey` credentials
- **B2**: Uses `application key id` and `application key` (different terminology)
- **Impact**: B2 adapter uses `APIKeyRef`/`ApplicationKeyRef` for credential references

### 6. HTTP Headers Returned
- Both: Return ETag and x-amz-version-id headers consistently for versioned objects
- **B2 Specific**: Always returns immutable version IDs (never "null")

### 7. CORS
- **Wasabi**: Full S3 CORS configuration support via PUT Bucket Cors
- **B2**: CORS supported via same PUT Bucket Cors operations

### 8. Object Lock / Retention
- **Wasabi**: Supports object retention and legal hold via GetObjectRetention, GetObjectLegalHold
- **B2**: Also supports GetObjectRetention, GetObjectLegalHold (per API docs)
- Both implement compliance mode with governance/locked states

### 9. Encryption
- **Wasabi**: SSE-S3, SSE-KMS, SSE-C supported
- **B2**: SSE-B2 (Backblaze-managed), SSE-C supported; SSE-KMS not supported

### 10. Multipart Uploads
- **Wasabi**: Full multipart upload support via standard S3 APIs
- **B2**: Full multipart upload support with same S3-compatible endpoints

## Implementation Gaps and Fixes Needed in Current B2 Adapter

### 1. Credential Field Names
The B2 adapter uses:
```go
APIKeyRef     string // corresponds to "application key id"
ApplicationKeyRef string // corresponds to "application key"
```

While Wasabi uses:
```go
AccessKeyIDRef   string
SecretAccessKeyRef string
```

**Recommendation**: Keep B2-specific field names in b2storage package to avoid confusion.

### 2. SHA-256 Verification Efficiency
The current B2 adapter's `Get()` method computes hash from downloaded body:
```go
contentBytes, readErr := io.ReadAll(resp.Body)
contentHash = contentBytes // Use actual content for SHA-256 computation
```

**Problem**: This is inefficient and doesn't properly compute SHA-256. The response body is treated as the hash itself.

**Fix Needed**: Implement proper SHA-256 hashing of the content, or rely on the ETag if B2 provides correct MD5-based ETags.

### 3. Multipart Upload
The current adapter doesn't implement multipart upload operations. For large objects (>100MB typically), this is a limitation.

**Fix Needed**: Implement `CreateMultipartUpload`, `UploadPart`, and `CompleteMultipartUpload` capabilities if required by the protocol.

### 4. ETag Format Handling
B2 returns ETags in standard S3 format (MD5 hash with quotes, e.g., `"d41d8cd98f00b204e9800998ecf8427e"`).

**Check**: Verify that the adapter handles quoted ETags correctly when comparing against expected checksums.

## Required Offline Test Cases

The following test cases should be added to `offline_test.go`:

### Test 1: Upload with SHA-256 Verification
- Scripted response returns object with proper Content-Length and Content-MD5 headers
- Adapter computes SHA-256 of received content and verifies against expected checksum
- **Incompatibility**: Current implementation doesn't compute proper SHA-256

### Test 2: Wrong-Version Rejection
- Put an object, then Get requesting a different version ID should be rejected
- B2 returns immutable version IDs; controller must match observed version exactly

### Test 3: Environment/Bucket Isolation
- Verify that operations on one bucket don't leak to another
- B2's ACL limitation (bucket-level only) means cross-bucket access control doesn't work as expected

### Test 4: ETag Format Compatibility
- PUT an object and verify the returned ETag matches the computed MD5
- Check for proper quote handling in JSON output

### Test 5: Missing Object Tagging
- Attempt to read object tags (B2 returns empty)
- Verify adapter doesn't crash or misinterpret empty tag list

### Test 6: CORS Configuration
- PUT Bucket Cors with B2-compatible CORS rules
- GET Bucket Cors should return the configured rules

## Recommendations for Operator Staging Preflight

Create `B2_PREFLIGHT.md` with the following checks:

1. **Synthetic Test Object Upload**: Upload a small test file (e.g., "test.txt" with known content) using offline mock
2. **Readback Verification**: Download the test object and verify SHA-256 hash matches original
3. **Version ID Echo**: Put object with versioning, Get returns matching x-amz-version-id header
4. **Wrong-Version Rejection**: Attempt to Get a non-existent version and verify rejection
5. **Environment Isolation**: Verify operations on one "bucket" don't affect another

## Conclusion

Backblaze B2 is compatible with the S3-compatible API for basic object storage operations (PUT, GET, HEAD, LIST, COPY, DELETE). The main incompatibilities are:

1. Limited ACL support (bucket-level only)
2. No object tagging support
3. Buckets versioned by default
4. ETag format handling (MD5 with quotes, same as standard S3)
5. Different credential field names

The current B2 adapter implementation needs to address:
- Proper SHA-256 computation in Get/Head operations
- Implementation of multipart upload if required by protocol
- Better documentation of B2-specific limitations
