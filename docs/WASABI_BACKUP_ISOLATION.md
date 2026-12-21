# Isolate Wasabi backups from disposable Minecraft backends

Use this supervised path for a single archive from an isolated Minecraft world. The controller copies a verified ingest version to a fresh protected key and emits an exact-version receipt. Keep the last known-good receipt and archive until a separate restore drill passes. This procedure grants no permission to destroy a virtual machine.

## Separate the identities and storage

Use a dedicated private versioned bucket for one world and environment. The examples use `gsc-example-isolation`, `instance-a` and the fixed `backups/` layout. Replace those example identifiers before reviewing the policies. Review all identity and bucket grants, and validate the rendered policies in an isolated account. Keep retention administration separate from all three identities. Review bucket versioning, expiration and Object Lock settings with the storage administrator before relying on a recovery window. [Wasabi access separation](https://docs.wasabi.com/docs/how-do-i-set-up-wasabi-for-user-access-separation) · [Wasabi immutability](https://docs.wasabi.com/docs/immutability-compliance-and-object-locking)

| Identity | Grant |
| --- | --- |
| Disposable backend | [Ingest policy](../configs/wasabi-backup/backend-ingest.example.json) permits an upload only under `backups/ingest/<exact-instance-id>/`. Give each instance its own identity. It has no read, delete, promotion or retention rights. |
| Controller | [Promotion policy](../configs/wasabi-backup/promotion.example.json) reads exact ingest and protected versions and creates protected objects. It can inspect bucket versioning and the destination. Keep both key files on the controller. |
| Independent recovery | [Recovery policy](../configs/wasabi-backup/recovery.example.json) can get exact protected versions. Keep its key files and a trusted copy of the receipt on a separate recovery host. |

New bootstraps refuse the old `minecraft-sync.sh` mirror. For any existing VM that received a write-capable legacy credential, revoke that grant before relying on isolation. Use a separate read-only seed credential for the bootstrap's initial rclone copy and keep that seed in a separate location from ingest and protected backups. Never pass a controller or recovery key to the guest. [Bootstrap asset](VULTR_BOOTSTRAP.md)

## Supervised promotion and restore

1. Stop and quiesce the scoped staging workload. Prepare one archive, review its contents, and calculate its byte count and SHA-256. Use a single S3 `PutObject` to upload to `backups/ingest/<instance-id>/<capture-id>`. Both IDs use lowercase ASCII letters, digits or hyphens and begin with a letter or digit. Record the response's exact version ID. This path accepts up to 5 GiB and requires a nonempty archive.
2. On the controller, create a trusted local JSON input with `instance_id`, `capture_id`, `version_id`, `size_bytes`, and `sha256`. Verify provenance and the expected checksum independently of the upload acknowledgement. Provide the promotion identity through the named credential files `gsc-wasabi-promotion-access-key-id` and `gsc-wasabi-promotion-secret-access-key` in `CREDENTIALS_DIRECTORY`.

   ```text
   controller wasabi-backup promote --bucket BUCKET --region REGION --endpoint HTTPS_ENDPOINT --input upload.json --output protected-new.json
   ```

   Promotion requires enabled bucket versioning and an operator-owned private local output directory that supports hard links and directory sync. It reads the exact ingest version, verifies the digest and size, and durably writes a `protected-new.json.pending` intent before sending one copy request. It verifies the exact protected version before publishing the receipt. Preserve the pending file with the receipt. Rerunning the same command after an interruption inspects the reserved destination and verifies its version without sending a second copy. If no verified copy is found, keep the previous backup and review the pending destination with the storage operator before authorizing a new promotion. Keep protected versions outside automatic expiration and retain the previous recovery receipt through the restore drill. [S3 copy and version permissions](https://docs.aws.amazon.com/AmazonS3/latest/userguide/using-with-s3-policy-actions.html)

3. On an independent host, use `gsc-wasabi-recovery-access-key-id` and `gsc-wasabi-recovery-secret-access-key` in `CREDENTIALS_DIRECTORY`. Copy the trusted receipt there out of band. Restore to a new path on a local filesystem that supports hard links so the verified file can be published atomically.

   ```text
   controller wasabi-backup restore --bucket BUCKET --region REGION --endpoint HTTPS_ENDPOINT --input protected-new.json --output world-drill.tar
   ```

   Restore reads the receipt's exact protected version and publishes the local archive only after checking its size and SHA-256. Review the archive before extracting it into a disposable, isolated world. This proves archive integrity. Game-level readiness, inventories, lineage and safe world extraction need their own check. The receipt is outside the managed `server.backup` lifecycle and does not grant destroy approval.

## Planned: direct restore to a verified replacement VM

This is a proposed cold-wake optimization, not an enabled restore mode or a replacement for the independent recovery drill above. The controller remains responsible for authorization, backup selection, and readiness; the guest downloads the archive directly from Wasabi so the controller does not relay the payload.

1. Select the authorized, verified backup for the intended world and generation. Pin its bucket, key, exact version ID, size, and SHA-256 from the trusted record. Never substitute the latest object or silently fall back to another backup.
2. Verify the exact replacement VM and SSH host identity through the existing [host-key handoff](SUPERVISED_PILOT.md#ssh-keys-and-the-host-key-handoff) or an independently verified host key. Only then deliver a short-lived [presigned HTTPS download URL](https://docs.wasabi.com/docs/more-options-for-folders-and-files) for a GET of that exact version. The guest receives no reusable Wasabi credential or permission to list, write, or delete. Treat the URL as a bearer secret: keep it out of bootstrap user data, command-line arguments, logs, and durable records. If it expires, recheck authorization and guest identity before issuing a new URL for the same version.
3. Download into private, inactive staging. Enforce the expected byte count and staging limit, verify SHA-256 against the trusted record, safely extract, and validate the restored world before activating it. A mismatch, interrupted download, or unverified guest leaves Paper stopped and players in the lobby. Do not mark the VM ready or register it with Velocity until the existing restore, game and route checks pass.

Before enabling, test exact-version binding, expiration, interrupted transfers, corrupt archives, wrong guest identity, and secret redaction with synthetic fixtures. In a separately authorized staging rehearsal, compare controller-relayed and direct cold wakes using the same archive, measuring time to readiness and bytes downloaded, including retries. Preserve the controller-relayed path and all existing safety gates; this plan does not modify Protocol 1.0.0 or authorize live changes.

## Supervised rehearsal still required

Use only a dedicated staging bucket and synthetic data. Check these cases using separate provider identities.

- Verify the effective policies for all three staging identities, including inherited grants. Confirm the backend can PUT in its own ingest area and is denied neighboring ingest writes, protected overwrite or copy, delete and version delete, and lifecycle or retention changes. Check that versioning is enabled and protected versions are excluded from automatic expiration. Record the actual retention and any Object Lock settings.
- Upload a newer version at the same ingest key. Promote the explicitly approved earlier version. Submit a wrong checksum and confirm the previous receipt still restores and no new receipt is issued.
- In the planned interruption case, lose the reply after the provider may have accepted the copy. Rerun with the same intent and confirm only one copy was dispatched. A receipt requires an exact, verified destination version. If the copy cannot be verified, the previous known-good backup stays in use.
- With the source VM unavailable, use only the independent recovery identity and the trusted receipt to read the exact protected version. Confirm that writes and unversioned reads are denied and verify the synthetic world's files and in-game markers. Keep automatic VM deletion off.

### Tally download bytes in both paths

Use the same synthetic archive for the normal and interrupted paths. For each path, record bytes actually downloaded from Wasabi by purpose. Use client transfer counters or the request IDs and `BytesSent` from existing authorized staging logs. Include partial responses and every retry. Count the initial attempt and resume together in the interrupted column. Keep metadata and error response bytes separate from archive and artifact payloads. Exclude upload bytes and the server-side copy itself from client download totals. Mark stages outside the rehearsal as unmeasured. [Wasabi log traffic accounting](https://docs.wasabi.com/docs/logs-using-the-bucket-logs-and-generating-a-report)

| Download purpose | Normal path bytes | Interrupted path bytes |
| --- | ---: | ---: |
| Fresh wake seed or world restore from Wasabi | | |
| Fresh wake release artifacts from Wasabi | | |
| Controller verification of the exact ingest version | | |
| Controller protected-copy readback or reconciliation | | |
| Independent recovery drill | | |
| Metadata and error responses | | |

For the monthly Vultr estimate, multiply bytes per fresh wake by expected fresh wakes. Add promotion download bytes using separate expected counts for normal and interrupted promotions, and add independent restore bytes by drill frequency. Label any extrapolation from a different host or archive size. Leave wake traffic unestimated when the relevant bytes are unmeasured. Keep verification reads in both paths.

The automated fixture validates these policy examples and the controller's exact-version checks. Live Wasabi policy enforcement and retention behavior remain unverified.
