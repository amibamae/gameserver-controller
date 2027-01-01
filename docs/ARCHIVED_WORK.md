# Archived development work

[GitHub archive batch tags](https://github.com/amibamae/gameserver-controller/tags) preserve retired branch history without cluttering the active branch list or creating one permanent tag per branch. An archive-only commit has a manifest and the preserved tips as parents; its tree is not a release, a production merge, a support claim, or instructions to deploy old code. Active work belongs on short-lived branches and pull requests.

## Archive index

Batch [`archive/batch-2026-12-29-01`](https://github.com/amibamae/gameserver-controller/commit/07eb088a68bb35fc55a12588f27a7b70328da3e7) preserves the two original tips below as direct parents. [Batch manifest](https://github.com/amibamae/gameserver-controller/blob/07eb088a68bb35fc55a12588f27a7b70328da3e7/ARCHIVE.md). Both pull requests were closed without merging on 2026-12-29 at the owner's request, after the tag was verified to preserve both tips. The remote branches are kept.

| Original branch | Preserved tip | Disposition and follow-up |
| --- | --- | --- |
| `opencode/build/synthetic-testing-rebuild` | [`3fd10eff0a`](https://github.com/amibamae/gameserver-controller/commit/3fd10eff0a506d487253617faa0ed675cbad17c2) | Closed [#760](https://github.com/amibamae/gameserver-controller/pull/760). Its snapshot files are identical to main. Its scheduler change is superseded by [#719](https://github.com/amibamae/gameserver-controller/pull/719): for a server that ignores billing it reports a shutdown request that was never made. Its demo scripts call a `controller-setup` option that does not exist; `TestRestoredSnapshotServesWithLaterRevocationReapplied` covers the restore path. Nothing to port. Do not merge. |
| `opencode/build/synthetic-testing-demo-main` | [`10f86123cd`](https://github.com/amibamae/gameserver-controller/commit/10f86123cd3c132a40e0498ac6694d2c78bd2e97) | Closed [#767](https://github.com/amibamae/gameserver-controller/pull/767). Its Paper adapter reports installed, ready and healthy without checking anything, and its `0.21.0-draft` schemas conflict with the `game.*` capabilities of Protocol 1.0.0. No code to port. A production Paper game adapter is still missing on main; build it against the existing capabilities as its own task. Do not merge. |

### December 25 tag

The tag `archive/batch-2026-12-25-01` does not preserve the 15 tips that its message lists: it points to one ordinary commit, and none of those tips is reachable from it. Fourteen of them are preserved by the December 18 and December 22 batches below. The last, [`e4763a4faf`](https://github.com/amibamae/gameserver-controller/commit/e4763a4faf7fad80f3a87edba9406d742c5f77ce), was merged through [#759](https://github.com/amibamae/gameserver-controller/pull/759) and is in no archive batch. Do not rely on that tag, and do not move it.

### December 22 batch

Batch [`archive/batch-2026-12-22-01`](https://github.com/amibamae/gameserver-controller/commit/d6f64b4858f6048185142a5eccd05d83d556e977) preserves the four original tips below as direct parents. [Batch manifest](https://github.com/amibamae/gameserver-controller/blob/d6f64b4858f6048185142a5eccd05d83d556e977/ARCHIVE.md). The four remote branches were removed on 2026-12-22 with the owner's authorization, after the tag was verified to preserve every tip.

| Original branch | Preserved tip | Disposition and follow-up |
| --- | --- | --- |
| `opencode/build/idlescheduler-narrow` | [`90212f319a`](https://github.com/amibamae/gameserver-controller/commit/90212f319a8d4ac1edd04937f65e37ceab2c42fc) | Closed [#701](https://github.com/amibamae/gameserver-controller/pull/701), superseded by [#719](https://github.com/amibamae/gameserver-controller/pull/719). For a server that ignores billing it reports a shutdown request that was never made. Main's billing window was already correct. Do not merge. |
| `opencode/build/idlescheduler-test-fixture-fix` | [`249dd1caeb`](https://github.com/amibamae/gameserver-controller/commit/249dd1caeb279282ff4d6c79bceda1b9893188a3) | Follow-up to [#701](https://github.com/amibamae/gameserver-controller/pull/701), superseded by [#719](https://github.com/amibamae/gameserver-controller/pull/719), whose tests cover its window cases. It also changes the bytes of `plugins/velocity/gradlew`. Do not merge. |
| `opencode/build/idlescheduler-planning-delta` | [`c3f0bc5682`](https://github.com/amibamae/gameserver-controller/commit/c3f0bc568207c5ac4783d6cd100b617e6001aa23) | Superseded by [#719](https://github.com/amibamae/gameserver-controller/pull/719). Its single commit touches 1,021 files and deletes current work, including workflows. Never merge or cherry-pick it. |
| `dot/freebsd-service-proof` | [`d94aa115c4`](https://github.com/amibamae/gameserver-controller/commit/d94aa115c4d5ab617154b9440a7e5bf85a7f2ff1) | Superseded by [#698](https://github.com/amibamae/gameserver-controller/pull/698), which has the same guest script and a current workflow. |

### December 18 batch

Batch [`archive/batch-2026-12-18-02`](https://github.com/amibamae/gameserver-controller/commit/71612549adb60f8b2887f97c58ceff148ba616e3) preserves all ten original tips below as direct parents. [Batch manifest](https://github.com/amibamae/gameserver-controller/blob/71612549adb60f8b2887f97c58ceff148ba616e3/ARCHIVE.md).

| Original branch | Preserved tip | Disposition and follow-up |
| --- | --- | --- |
| `backup/main-b8ff42e5-2026-11-28` | [`b8ff42e5e8`](https://github.com/amibamae/gameserver-controller/commit/b8ff42e5e86777a60e6384c4860d89db61707126) | Recovery snapshot. Contains historical Proxmox client and adapter work; inspect `internal/proxmoxapi/client.go`, `client_test.go` and `internal/controllerruntime/adapter_proxmox.go` as references for a scoped current adapter. Do not import the generated binary, old wiring or Wasabi test deletions. |
| `claude/p10-backup-runtime-wiring` | [`c46f1e79a1`](https://github.com/amibamae/gameserver-controller/commit/c46f1e79a1ea119f99bc45b316e02a12a9a48e73) | Integrated through [#632](https://github.com/amibamae/gameserver-controller/pull/632). Do not merge again. The separate resumed-backup readiness follow-up is [#677](https://github.com/amibamae/gameserver-controller/pull/677). |
| `claude/post-1.0-cancellation-protocol` | [`6621434042`](https://github.com/amibamae/gameserver-controller/commit/66214340428bed8267f34bd6e625e219b0c09869) | Deferred proposal, including [design and outstanding work](https://github.com/amibamae/gameserver-controller/blob/66214340428bed8267f34bd6e625e219b0c09869/docs/POST_1_0_CANCELLATION.md). Revisit only with an authorized versioned cancellation design. Generic lifecycle transition changes are not safe to merge as-is. |
| `claude/provision-contract-clarifications` | [`5401eb0fc2`](https://github.com/amibamae/gameserver-controller/commit/5401eb0fc2d796726ff80cf8d2f15aa845db4442) | Old protocol proposal. [#672](https://github.com/amibamae/gameserver-controller/pull/672) covers management replay and lost create recovery. Deadline-only replay exposed a distinct API deadline persistence gap; a separately reviewed fix must keep the accepted deadline immutable on replay, preserve reconciliation after expiry, and avoid abandoning safety-critical lifecycle work. Do not rewrite Protocol 1.0.0. |
| `opencode/idempotency-fix` | [`61ff2db071`](https://github.com/amibamae/gameserver-controller/commit/61ff2db07194425b03d83812d72d66f348634f12) | Superseded. Current main compares binding digests and uses unambiguous length-prefixed resource lock keys. The older patch would regress the lock key encoding. No merge needed. |
| `dot/freebsd-arm64-cross-built-runtime` | [`3a8f538bf3`](https://github.com/amibamae/gameserver-controller/commit/3a8f538bf3e1c6924d0620aad5aae692408061f5) | Superseded by [#675](https://github.com/amibamae/gameserver-controller/pull/675), including separate cross-built test binaries per package and execution in the ARM64 FreeBSD guest. |
| `dot/macos-freebsd-full-suite` | [`f5cba8b5d1`](https://github.com/amibamae/gameserver-controller/commit/f5cba8b5d1a109b78c401aeedf6125b242864c4c) | Platform suite experiment consolidated in [#675](https://github.com/amibamae/gameserver-controller/pull/675). Current main also covers the FreeBSD no-follow error in the staging test. |
| `dot/freebsd-vm-smoke` | [`87dcc52894`](https://github.com/amibamae/gameserver-controller/commit/87dcc528943d6a0a3cc70d88cb9522233906cb1a) | Early QEMU guest smoke experiment superseded by [#675](https://github.com/amibamae/gameserver-controller/pull/675). Do not add a duplicate workflow. |
| `opencode/staging-lobby-wake-slice` | [`f6ef012bbc`](https://github.com/amibamae/gameserver-controller/commit/f6ef012bbc3fbd2226c47fdf406f9685b2969617) | Superseded prototype. [#683](https://github.com/amibamae/gameserver-controller/pull/683) and [#693](https://github.com/amibamae/gameserver-controller/pull/693) exercise the existing provision path, not the prototype `server.wake` operation. Do not restore the old prototype or merge its status files. |
| `fix-integration-test-fake-adapters` | [`957084e25`](https://github.com/amibamae/gameserver-controller/commit/957084e25560b0a3eb1fc106125dc0e069e988fa) | Superseded fake-adapter integration prototype. The real controller and Velocity wake path from [#683](https://github.com/amibamae/gameserver-controller/pull/683) and [#693](https://github.com/amibamae/gameserver-controller/pull/693) is authoritative. Do not reintroduce the prototype operation, mock store, or no-op schema validation. Unpublished local work was preserved separately. |

The original ten archive tags were verified before and after retirement of their branch refs; the batch anchor's ten direct parents were verified on GitHub before consolidating the individual tags on 2026-12-18. [#555](https://github.com/amibamae/gameserver-controller/pull/555) remains an active, gated PR, not an archive entry.

### Earlier archived work

Batch [`archive/batch-2026-12-10-02`](https://github.com/amibamae/gameserver-controller/commit/a1655b62d8715b9e55db1028d9412bf6d8112338) preserves the three original annotated archive tags from December 10. [Batch manifest](https://github.com/amibamae/gameserver-controller/blob/a1655b62d8715b9e55db1028d9412bf6d8112338/ARCHIVE.md).

| Original branch | Preserved tip | Disposition and follow-up |
| --- | --- | --- |
| `opencode/agent9/coordinated-retirement` | [`4f48e81921`](https://github.com/amibamae/gameserver-controller/commit/4f48e81921d7954cca30acc8da81f7cdc68adaf0) | Parked historical retirement work; recover only a confirmed missing, scoped contribution from current main. Preserve existing destructive-action safeguards and rehearsal gates. |
| `opencode/comparison-windows-linux` | [`a77ad335d1`](https://github.com/amibamae/gameserver-controller/commit/a77ad335d127ade58306bc51b54781e23d2e543b) | Historical platform comparison experiment. Compare against current portability tests before recovering anything; do not treat the historical checks as evidence of current support. |
| `opencode/lifecycle/qwen-verification` | [`e1be492d8e`](https://github.com/amibamae/gameserver-controller/commit/e1be492d8e5324586339589d74b102bd664de2c3) | Parked lifecycle crash-recovery verification. Inspect against current recovery tests before porting any genuinely missing evidence. |

All 13 original commit tips were verified accessible from GitHub after replacing the 13 individual archive tags with two batch tags. The original annotated tag records are retained in the earlier batch manifest.

## Retrieve archived work

In a dedicated GSC checkout, fetch and inspect the tag without changing the checked-out branch or touching another agent's worktree:

```bash
git fetch origin tag archive/batch-2026-12-18-02
git show --stat 66214340428bed8267f34bd6e625e219b0c09869
git log --oneline origin/main..66214340428bed8267f34bd6e625e219b0c09869
```

Before recovering any change, refresh current main, check task ownership and open PRs, and determine which behavior or evidence is genuinely missing. Create a new, focused task branch from current main, port only the relevant changes, and run the appropriate tests and review. Do not reopen or push the old archived branch unchanged, overwrite newer safeguards, or bypass existing gates.

## Maintaining the index

Every agent, including a newly assigned or delegated agent, follows this closeout workflow for completed, superseded, and deliberately deferred branches. Include it in new task assignments and handoffs.

1. Verify the exact branch tip and disposition. For an ordinary merged task, record the merge PR and commit, verify its useful changes and any history that needs retention are present, and retire the authorized branch. Check that no active PR or task depends on it. Do not retire a branch just because it is old.
2. When original history is worth keeping (including abandoned, superseded or deferred work and squash-merged work with useful original commits), collect reviewed published tips into a dated immutable tag named `archive/batch-YYYY-MM-DD-NN`. The tag points to an archive-only commit containing a manifest of original branch names and exact tips, with those tips as parents. It must not merge into main or contain deployable workflow or release content. Never publish local-only commits, untracked files, credentials, or private stashes to an archive.
3. Verify the remote batch tag resolves to that exact anchor and each original tip is reachable from it. With authorization, remove only the retired remote branch refs and redundant per-branch archive tags after this verification. Recheck all preserved tips afterward. Keep local branches, worktrees, and uncommitted work intact unless separately authorized. Never move a published batch tag. Use the GitHub-authenticated repository identity (with its verified email or account-specific noreply address) for archive commits; never invent an address that could attribute work to another account.
4. Add the batch, original branch names, exact commits, dispositions, and remaining work to this index. Release task claims. Recover a scoped change from an exact archived commit on a fresh current-main branch when needed, not by reopening a stale branch.

Archive tags are distinct from release tags. Keep batches small enough to review, reuse a single batch for a cleanup pass, and verify an immutable replacement retains every original tip before consolidating older batches. Do not close or archive active work or an unresolved safety gate.
