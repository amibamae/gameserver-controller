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

## Supervised rehearsal still required

Use only a dedicated staging bucket and synthetic data. Check these cases using separate provider identities.

- Confirm the backend PUT succeeds only under its instance. Try a neighboring ingest prefix, protected overwrite, delete and version delete, lifecycle and retention changes, and a protected copy. Confirm each is denied and the prior version is independently readable.
- Upload a newer version at the same ingest key. Promote the earlier explicitly approved version. Use a wrong checksum and interrupt a second copy. Confirm no new receipt is accepted and the previous receipt still restores. Check that provider responses include and honor exact version IDs.
- Remove the source VM from the exercise without deleting it. Restore from the protected receipt on the recovery host, with only the recovery credential. Confirm a write and an unversioned read are denied. Verify files and in-game markers in a fresh disposable world.
- Check deployed versioning, expiration, provider retention, and any Object Lock policy. Confirm the account's effective policies, including inherited grants. Keep automatic VM deletion off through this rehearsal.

The automated fixture validates these policy examples and the controller's exact-version checks. Live Wasabi policy enforcement and retention behavior remain unverified.
