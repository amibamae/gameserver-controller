# Wasabi storage adapter

`internal/wasabistorage` is the first Go implementation of the Wasabi storage
adapter. It advertises `storage.object.put`, `storage.object.get`,
`storage.object.head`, `storage.object.list`, `storage.object.copy`,
`storage.object.delete`, `storage.object.versioning.inspect`, and
`storage.object.retention.inspect`. It does not advertise
`storage.object.verify_checksum`. A configuration profile with
`implementation: wasabi` (see [configuration](CONFIGURATION.md)) makes
`controller serve` build and register this adapter. No workflow that uses
storage is registered in the runtime yet, so nothing calls it in a deployed
controller. Treat it as not yet validated against a live Wasabi account.

The adapter uses AWS SDK for Go v2 with a regional Wasabi S3 endpoint. It only
accepts HTTPS hosts under `wasabisys.com`, uses path-style bucket addressing,
and does not load the AWS environment, shared credential files, or instance
metadata credential chains. It does not follow redirects, so only the configured
endpoint receives signed requests. Upload and download bodies stay outside JSON-RPC.
Before sending an upload, the adapter spools it into a private temporary file
and verifies the declared length and SHA-256. This avoids writing malformed
data to Wasabi, at the cost of temporary disk space up to `MaxObjectBytes`.
The upload is multipart-capable and uses one part at a time. If it
fails, including by running out of time, the adapter spends up to 5 more seconds
removing the parts already stored. That needs the
`s3:AbortMultipartUpload` permission, and a failed removal is not reported. Parts
can still stay behind, for example when the controller is killed or the provider
is unreachable, so set a bucket lifecycle rule that aborts incomplete multipart
uploads. Downloads stream
directly to the controller-provided bounded destination and are only reported
complete after size and SHA-256 checks pass. Provider version IDs are returned
when available. ETags are reported as metadata and are never treated as
checksums.

## Profile construction

One adapter instance represents one adapter ID, storage profile, and
environment. Use separate adapter instances and Wasabi sub-user keys for
production and staging. A runtime can build the profile with fields in this
shape:

```go
wasabistorage.Config{
    AdapterID:          "storage.wasabi-staging",
    StorageProfileID:   "wasabi-staging",
    EnvironmentID:      "staging",
    Container:          "example-staging-backups",
    KeyPrefix:          "server/",
    Region:             "us-west-1",
    EndpointURL:        "https://s3.us-west-1.wasabisys.com",
    AccessKeyIDRef:     "systemd-credential://wasabi-staging-access-key-id",
    SecretAccessKeyRef: "systemd-credential://wasabi-staging-secret-access-key",
    MaxObjectBytes:     1073741824,
    RequireVersionIDs:  true,
}
```

Resolve credentials through `internal/credential` at invocation time. The
access key ID and secret access key are separate encrypted systemd credentials;
neither value belongs in YAML, command arguments, process environment, operation
records, or logs. Keep production and staging references distinct. The adapter
only resolves the two references pinned in its profile and requires both to be
present in the invocation context.

`Container` and slash-terminated `KeyPrefix` fence every object operation to
one configured bucket and key namespace. The invocation environment must also
match the profile. Cross-environment reads, including staging restore from a
production backup, need a separate explicit authorization path and are not
implemented.

`MaxObjectBytes` is a required profile bound. It cannot exceed the S3
10,000-part limit with a maximum 128 MiB part. The adapter limits each stream
to that bound and uses one upload part at a time. Set `RequireVersionIDs` when
the storage policy requires an immutable
provider version; upload, head, and get then fail closed if Wasabi returns no
real version ID. Enable bucket versioning before using this setting.

Give each backup a unique object key. The adapter does not implement
controller policy itself. In particular, an upload to a reused key can replace
the current object when bucket versioning is disabled. The core must allocate
exact backup keys and perform readback verification before marking a backup
complete.

## List, copy, delete, and inspection

- **List** returns one page of current objects under a prefix that must start
  with the profile's `KeyPrefix`. It does not list old versions. Continuation
  tokens wrap the provider token with an HMAC bound to the adapter instance,
  environment, container, and prefix; a token from another prefix, another
  adapter instance, or an earlier process is rejected. A truncated provider
  page without a usable token is reported as `unknown`.
- **Copy** is a server-side copy within the same profile, limited to 5 GiB. It
  checks the exact source version and size, refuses to overwrite an existing
  destination, and reports `copied` only after reading the new object back and
  matching the expected size and SHA-256. A copy that fails after the provider
  call is reported as a possible side effect so the core reconciles it. The
  copy request is sent once and never retried, because each repeat could create
  another object version. The
  existence check and the copy are not atomic; the core must still allocate
  unique destination keys.
- **Delete** removes exactly one version. Requests without a real version ID,
  including the mutable `null` version, are rejected, so the adapter cannot
  broaden a delete. An `if_match_etag` is compared against the exact version
  before deletion. The result comes from inspecting the version afterwards.
  A delete without a reply may be sent again, because that version can only be
  removed once.
  Core authorization, retention checks, and audit remain the core's job.
- **Versioning inspection** maps the bucket status to `enabled`, `suspended`, or
  `disabled`; a failed call reports `unknown`.
- **Retention inspection** reports object-lock mode, retain-until time, and
  legal hold for one object version. A bucket without object lock reports
  `none` and `off`; any other failure stays `unknown`.

## Validation status

The package tests use an in-memory S3 API fake and validate every request and
result against the embedded protocol schemas. The retry and cleanup tests run the
real AWS client over a scripted HTTP transport. None of them contacts Wasabi, validates a live key policy, or tests a
real Wasabi account. Before wiring the adapter into a runtime, finish
configuration and secret-reference integration, add lifecycle and
cross-environment tests, and run an isolated staging upload/readback using a
dedicated bucket and least-privilege key. Do not use production credentials for
that test.

Wasabi documents regional [service URLs](https://docs.wasabi.com/docs/service-urls-for-wasabis-storage-regions)
and S3 SDK compatibility. The adapter follows the AWS SDK v2 custom endpoint
pattern and pins a release compatible with this repository's Go 1.23 baseline.
