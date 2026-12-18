# Archived development work

[GitHub archive tags](https://github.com/amibamae/gameserver-controller/tags) preserve the exact last commits of branches that were retired without merging their entire history. These tags are **not releases**, support claims, or instructions to deploy old code. Active work belongs on short-lived branches and pull requests.

## Archive index

| Archived branch / tag (prefix `archive/2026-12-18/`) | Preserved tip | Disposition and follow-up |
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

All ten archive tags were verified at these exact commits before and after removal of the original remote branch refs on 2026-12-18. [#555](https://github.com/amibamae/gameserver-controller/pull/555) remains an active, gated PR, not an archive entry.

## Retrieve archived work

In a dedicated GSC checkout, fetch and inspect the tag without changing the checked-out branch or touching another agent's worktree:

```bash
git fetch origin tag archive/2026-12-18/claude/post-1.0-cancellation-protocol
git show --stat archive/2026-12-18/claude/post-1.0-cancellation-protocol
git log --oneline origin/main..archive/2026-12-18/claude/post-1.0-cancellation-protocol
```

Before recovering any change, refresh current main, check task ownership and open PRs, and determine which behavior or evidence is genuinely missing. Create a new, focused task branch from current main, port only the relevant changes, and run the appropriate tests and review. Do not reopen or push the old archived branch unchanged, overwrite newer safeguards, or bypass existing gates.

## Maintaining the index

Every agent, including a newly assigned or delegated agent, follows this closeout workflow for completed, superseded, and deliberately deferred branches. Include it in new task assignments and handoffs.

1. Verify the branch tip and disposition. For a merged task, record the merge PR and commit. Check that no open PR or active task still depends on the branch. Don't retire a branch just because it's old.
2. With authorization to retire it, create `archive/YYYY-MM-DD/<original-branch>` at the exact tip and verify the remote tag before removing the old remote branch. Keep local branches, worktrees, and uncommitted work intact unless separately authorized. Never move a published archive tag.
3. Add the tag, original branch name, exact commit, disposition, and any remaining work to this index. Release the task claim and verify the old remote branch is gone and the archive still resolves to the same commit.

Archive tags are not release tags. Don't close or archive a branch that still has active work or an unresolved safety gate.
