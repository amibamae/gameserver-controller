# Backup storage costs and provider migration

This is an operator guide, not a new storage adapter or an enabled policy. Keep the existing [live rehearsal gate](RECOVERY_STAGING_CHECKLIST.md) and [idle-retirement safeguards](ROADMAP.md). Compare providers with a real wake and backup rehearsal before depending on projected savings.

## Measure a full lifecycle

Count a wake when a fresh instance actually restores a world, not when someone clicks Join. Start with the measured archive size, wakes per day, and completed backups per day. Use the same region, billing period, byte units, and retention assumptions for both providers.

| Measure | Include |
|---|---|
| Bytes written per backup | Capture archives, separate ingested and protected copies, manifests, retried writes that create additional versions, and retained versions. Count physical copies, not just logical restore points. |
| Bytes read per wake | The selected backup, artifacts, and partial or retried downloads. A disposable backend with an empty disk needs the complete world even if its backup repository is incremental. |
| Other bytes read | Upload verification, promotion readback, reconciliation, and recovery drills. A readback is not a second stored copy; a provider-side copy is. |
| Average active storage | Current and historical restore points, noncurrent object versions, protected copies, and temporary data for as long as each remains billable. |
| Other charges | Minimum monthly storage, early deletion or overwrite, egress allowance and overage, request fees, compute lifetime and any extra network costs. Check account-wide usage and plan terms. |

Monthly wake bytes are roughly `fresh wakes per day × days × measured bytes per wake`. Estimate backup reads separately using completed backups and the measured bytes per verification. For example, three wakes a day means about 90 restores in a 30-day month; twelve means about 360, before backup verification reads. Use the trace described in the [Minecraft rehearsal](MINECRAFT_REHEARSAL.md#collect-one-staged-wake-trace) and the [Wasabi download accounting checklist](WASABI_BACKUP_ISOLATION.md#tally-download-bytes-in-both-paths). Do not assume that a provider's lowest storage price also means the lowest total cost.

[Wasabi Pay-Go](https://wasabi.com/pricing/faq) distinguishes its active-storage minimum from the minimum lifetime of an object. A quick overwrite is not a way around early-deletion billing. If the account has unused paid storage and the plan has a 90-day minimum lifetime, retaining eligible old backups through that lifetime may cost less than rotating them sooner. Keeping them longer does not further reduce the early-deletion charge. [Backblaze B2](https://www.backblaze.com/cloud-storage/pricing) has no minimum storage duration, but charges for downloads beyond its allowance; use actual average storage when estimating that allowance. Neither example selects a provider or implies the current GSC workflow is qualified on that provider. Check current terms and sustainable egress for each candidate.

## Bound retention without weakening verification

- Keep the current known-good restore point and a minimum count of verified rollback points. Apply age-based cleanup only to eligible old backups; never expire a pinned restore point, a protected version, or data still needed by a retained snapshot. Confirm whether lifecycle rules remove versions or only hide them, and alert on usage before hitting the operator's limit.
- For a single-dataset disposable shutdown, the acceptance target is **one new full archive per completed shutdown**, not one upload plus a second full copy by default. Reserve and persist a destination for each operation and dataset. After an ambiguous upload, reconcile the exact destination and bytes rather than blindly uploading again. Test concurrent/replayed requests and a lost upload reply against exact object versions and assert no duplicate full archive was created. If the workflow deliberately uses ingest plus protected promotion, budget both and use the documented reconciliation path. Never skip independent readback or destroy an instance without its verified backup.
- For large or frequently backed-up worlds, evaluate deduplicated snapshots with a tested full-archive option. Keep current deployments unchanged. Consider making deduplicated snapshots the default for **new, supported profiles** only after cold restoration onto a blank instance, integrity and retention checks, lost-write and missing-data tests, and measured backup and wake times. Do not silently switch formats or fall back to a large full upload if an incremental backup fails. Keep cleanup separate from backup completion.

## Change providers with a rollback path

1. Verify the candidate's supported operations in isolation: independent reader and writer permissions, exact object identity and version lookup, checksum and byte-count verification, and applicable retention or object-lock behavior. An S3-compatible or self-hosted endpoint is not necessarily equivalent. Keep self-hosted storage private and keep an off-site recovery copy that does not depend on the same host, disks, power, or network.
2. Copy an independently verified restore point to a separate candidate bucket or prefix. Keep the source unchanged. Record the source and destination identities, checksum, size, and lineage; verify the destination by reading the exact copy back. Do not reuse production write credentials for the rehearsal.
3. In separately approved staging, restore to a fresh backend with the candidate's read credentials. Verify the world and readiness, then save, upload, independently verify, and recover a new backup through the candidate. Measure downloaded and persisted bytes and test the ambiguous-upload case. Keep automated deletion and production traffic off during the rehearsal.
4. Approve cutover separately. Switch read and write profiles together once the verified restore point and rollback plan are ready. Preserve the old store and credentials needed for rollback until the new provider passes both live-path checks and the operator has signed off. A rollback must use a verified point without discarding newer authoritative world data. Deleting historical data or cancelling the old account is a separate decision.
