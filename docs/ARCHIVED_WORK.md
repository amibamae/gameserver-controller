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

All five archive tags were verified at these exact commits before and after removal of the original remote branch refs on 2026-12-18. [#555](https://github.com/amibamae/gameserver-controller/pull/555) remains an active, gated PR, not an archive entry.

## Retrieve archived work

In a dedicated GSC checkout, fetch and inspect the tag without changing the checked-out branch or touching another agent's worktree:

```bash
git fetch origin tag archive/2026-12-18/claude/post-1.0-cancellation-protocol
git show --stat archive/2026-12-18/claude/post-1.0-cancellation-protocol
git log --oneline origin/main..archive/2026-12-18/claude/post-1.0-cancellation-protocol
```

Before recovering any change, refresh current main, check task ownership and open PRs, and determine which behavior or evidence is genuinely missing. Create a new, focused task branch from current main, port only the relevant changes, and run the appropriate tests and review. Do not reopen or push the old archived branch unchanged, overwrite newer safeguards, or bypass existing gates.

## Maintaining the index

When retiring a branch with useful history, verify the exact tip, check that no active PR or task depends on it, and create and verify an archive tag before removing the old remote branch. Record its purpose, disposition, and any actionable follow-up here. Never move a preserved tag after publication; keep local uncommitted work and recovery data safe separately. Archive tags should remain distinct from release tags.
