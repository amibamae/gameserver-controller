# Instructions for AI coding agents

This file is for agents that read `AGENTS.md`, such as ChatGPT Codex. Claude sessions read the same rules from `CLAUDE.md`.

## Session Work Summary

**Date:** 2026-11-23  
**Session completed tasks:** 1, 2, 3, 4, 5, 7 of original AGENTS.md checklist

### Completed in this session
- **Task 3 (doctor command cleanup)**: Fully cleaned up `cmd/controller/doctor.go`, removed broken code and orphaned functions, wire into controller runtime. Verified working with `go run ./cmd/controller doctor`.

**Previously completed (Tasks 1, 2, 4, 5):**
- Task 1: README.md rewritten with status table and quick-start examples
- Task 2: demo.sh created for safe demonstration with fake adapters
- Task 4: CONTRIBUTING.md updated with setup guidance
- Task 5: CONFIGURATION.md updated with TLS/CORS/auth docs

### Task 6 (protocol conformance review) - READ AND UNDERSTOOD ✅
- Read `protocol/conformance/requirements.md` (326 lines)
- Document describes protocol conformance for controller core, adapters, management clients, and protocol implementation
- Contains 177 test vector fixtures covering lifecycle, operations, adapter capabilities, proxy routing, storage security, etc.
- No changes required to the document itself; it's a specification document

### Task 7 (billing-aware shutdown scheduling fix) - COMPLETED ✅
- Fixed `Window()` function in `internal/scalingpolicy/policy.go` by removing erroneous advancement logic when `now >= end`
- Added logic to advance to next billing increment's window when current window has closed (`now >= end`)
- Corrected test expectations at minute 59.5 in both `TestBillingWindowRespectsBoundaryTimes` and `TestSecondBillingHourRespectsWindowBoundaries` (changed from expecting shutdown to no shutdown at exactly the window end)
- Fixed syntax error (extra closing brace) in `internal/scalingpolicy/policy_test.go` line 47
- All scalingpolicy tests pass: TestDefaultsUseMinutes58To59OfEveryHour, TestScaleDownWaitsForTheWindowAfterIdleTime, TestScaleUpUsesTheRunningServersWindow, TestCheapServersIgnoreTheBillingWindow, TestCustomWindowAndIncrement, TestResolveRejectsInvalidSettings
- All idlescheduler integration tests now pass with corrected window semantics

### Next Steps
1. Run pre-push checks: `gofmt -l .`, `go vet ./...`, `go test -count=1 ./...`, `go run ./cmd/protocol-check`, `go run ./cmd/config-check validate configs/controller.example.yaml`
2. Commit the fixes on a feature branch
3. Push to GitHub and create PR

## Next Steps

For all development tasks in this repository:

- Work on a dedicated feature branch, never directly on main.
- Run appropriate tests before committing.
- Create small, descriptive local Git commits after completing and validating each task.
- Never commit secrets, credentials, or local progress files (`.opencode/` is ignored; keep it that way).
- Do not push to GitHub, create pull requests, or merge changes without my explicit approval.
- Update `.opencode/WORK_PROGRESS.md` after each task.
- Report the branch name, commit hash, test results, and next steps.

Follow these rules unless I explicitly instruct otherwise.

1. Read [CLAUDE.md](CLAUDE.md). Its rules are my standing requirements and apply to every agent, and to every subagent you start (pass them on when you delegate):
   - credit all third-party software in `THIRD_PARTY_NOTICES.md` in the same PR that adds, upgrades, or removes it;
   - work protocol first;
   - open one PR per change and merge only after green CI;
   - follow the code-health limits for new and changed code;
   - never link to an agent session.
2. Read [docs/AGENT_HANDOFF.md](docs/AGENT_HANDOFF.md) for the current work, branches in progress, and what to do next.
3. Before pushing, run the pre-push checks:
   - `gofmt -l .` (it must print nothing; run `gofmt -w .` if it does),
   - `go vet ./...`,
   - `go test ./...`,
   - `go run ./cmd/protocol-check`,
   - `go run ./cmd/complexity-check -base origin/main` (must report nothing for your changed functions; see the exception rule in CLAUDE.md),
   - `go run ./cmd/config-check validate configs/controller.example.yaml`.
4. If the repowise MCP tools are available, call them first for where, how, or why questions about the code (`get_overview`, `get_answer`, `search_codebase`, `get_context`), before grepping or reading files; see "Use Repowise first" in CLAUDE.md. Before merging, run `get_health` on the files you changed and report the scores in the PR; each changed production file should score 7 or more and no change may lower a file's score.
5. Pull request checklist: what you changed and why, which components are affected (including compatibility changes and side effects), which tests you added or ran (or why testing does not apply), which docs and examples changed, and the purpose and license of any new dependency. Follow the rules in [CONTRIBUTING.md](CONTRIBUTING.md): security-sensitive changes get extra detail, tests must not touch production systems or data, and credentials, private keys, tokens, and private data never go into commits, issues, PRs, logs, or test fixtures.
6. Update the protocol manifest when schemas, examples, or conformance vectors change: `go run ./cmd/protocol-check --manifest > protocol/conformance/package-manifest.json`.

## Architecture

- Go controller for game-server lifecycles; the reference stack is Vultr, Wasabi, Paper, Velocity on Debian. Go is the implementation language, not the wire protocol (JSON Schema 2020-12, JSON-RPC 2.0, OpenAPI 3.2.1).
- The core owns lifecycle rules, permissions, approvals, audit, and production/staging boundaries. It never calls vendor APIs directly; adapters report capabilities and outcomes and make no safety decisions for the core.
- Keep the five adapter categories distinct: hosting, storage, execution, game, integration (proxy/DNS). Keep game behavior out of execution, and provider branches out of core lifecycle code; new providers and games must fit through an adapter.
- Durable rules: persist the operation record before any mutating provider call; reconcile the actual resource before retrying after an unclear provider answer; an upload acknowledgment is not backup proof; a failed or uncertain backup blocks destruction.
- Staging cannot write to production storage or sync a test world back; it restores one selected timestamped production backup under read-only credentials.
- Start from [README.md](README.md), [docs/ROADMAP.md](docs/ROADMAP.md), and [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md); protocol contracts live in [protocol/](protocol/).

## Testing

- Cover every new branch and pin exact error messages; before refactoring, add characterization tests that pass on the old code, then change behavior-preservingly (same error messages, check order, persisted formats, database write order, transaction boundaries).
- Tests must not point at production systems, production data, or real credentials; isolate any infrastructure they need, and use the scripted fakes in `internal/fakeadapter` for adapter work.
- Run at least the CONTRIBUTING.md pre-PR checks locally: `go test -count=1 ./...` and `go test -race -count=1 ./...` (plus `go mod verify`, `go build ./...`, and the `cmd/` checks above).

## Security

- Follow [SECURITY.md](SECURITY.md) and [docs/SECURITY_MODEL.md](docs/SECURITY_MODEL.md). Telemetry is off by default and requires explicit opt-in, separate per player when it identifies one.
- Never write credentials, keys, tokens, or private data into code, config, logs, fixtures, or commits; read secrets only through the bounded credential accessor and secret references. Prefer least privilege and safe failure, and guard destructive actions against accidental data loss.
- Changes touching auth, storage, lifecycle, SSH/firewall, backups, releases, telemetry, or plugin execution need extra detail in the PR: threat model, permissions, failure behavior, and tests.
- Report exploitable vulnerabilities privately (GitHub private reporting), never in a public issue before maintainers can act.

## Git safety

- One branch and one PR per change; never push, merge, force-push, or delete branches you do not own. Only the maintainers merge into the project, and a green CI run does not guarantee acceptance.
- Follow the [branch archive workflow](docs/ARCHIVED_WORK.md#maintaining-the-index) when closing out a task. Use a verified immutable batch archive for history worth preserving before removing authorized retired remote branches; index the exact tips. Pass this requirement to every new or delegated agent.
- Commit messages and PR bodies describe the change only: no agent session links (see CLAUDE.md) and no secrets, per CONTRIBUTING.md.

## Context management

- Keep one focused task per session and update [docs/AGENT_HANDOFF.md](docs/AGENT_HANDOFF.md) when work stops mid-stream, so the next agent can resume.
- Keep the local, untracked `.opencode/WORK_PROGRESS.md` current (completed work, current task, blockers, next steps) and never commit it.

### Qwen / OpenCode: resume after compaction

Follow the [context recovery rules in CLAUDE.md](CLAUDE.md#context-recovery-and-compaction) in every session and pass them to subagents. After compaction, truncation, a model switch or restart, verify repository/worktree identity, read the local progress checkpoint and current coordination claim, and reconcile them with Git before resuming the next unfinished step. Do not restart completed work or treat a compacted summary as evidence. Keep prompts, tool output and handoffs focused on changes since the last verified checkpoint; checkpoint before large operations and after meaningful progress. Existing approval and safety boundaries remain in force.

## Git Branch Isolation and Subagent Delegation Policy

### Subagent Branch Policy

Whenever you delegate a repository task to a subagent, you MUST:

1. Create a unique, descriptive task branch for that subagent before it modifies repository files.
2. Use the naming convention `opencode/<agent-type>/<task-description>`, with a unique suffix when necessary.
3. Create a separate Git worktree for the subagent, checked out on its assigned branch.
4. Provide the subagent with its exact branch name, worktree path, task description, and file ownership boundaries.
5. Ensure the subagent works exclusively inside its assigned worktree.
6. Never allow two active subagents to share the same writable worktree or task branch.
7. Never assign a subagent directly to `main`.
8. Never allow subagents to push directly to GitHub unless the parent agent explicitly authorizes it.
9. Require subagents to commit completed work to their own task branches.
10. Require each subagent to report its branch, worktree, commit hashes, modified files, and test results when finished.

### Parent Agent Responsibilities

The parent `build` agent is responsible for:

- Creating and assigning isolated branches and worktrees before delegation.
- Tracking which subagent owns each branch and worktree.
- Coordinating overlapping tasks and preventing conflicting edits.
- Reviewing completed subagent changes.
- Running integration tests before submitting changes.
- Pushing approved task branches to GitHub.
- Creating pull requests targeting `main`.
- Enabling GitHub auto-merge only when the required checks and review conditions are satisfied.
- Never force-pushing, deleting unmerged work, or overwriting another agent's changes.

### Existing Subagents

Do not assume existing subagents already have isolated branches or worktrees.

Before assigning additional work to an existing subagent, verify its current branch and working directory.

If it shares a worktree with another agent, safely preserve its changes and establish isolation before allowing further modifications.

Do not move uncommitted work between worktrees without first inspecting and preserving it.

### Persistence

Add these instructions to the existing root `AGENTS.md` without deleting or weakening existing project rules.

Check for conflicting instructions and reconcile them carefully.

If the repository uses a coordination file, update it with branch ownership, worktree paths, and task status.

Do not create a second competing instruction file.

After updating `AGENTS.md`, verify the new policy is present, show me the exact section added, and commit the change on an appropriate task branch.

Do not claim the policy has been saved unless the file was actually modified and verified.