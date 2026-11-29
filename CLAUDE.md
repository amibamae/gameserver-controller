# Instructions for AI assistants working in this repository

## Use Repowise first

When the repowise MCP tools are available, call them before grepping or reading files to answer where, how, or why questions about this codebase: `get_overview` to orient, `get_answer` or `search_codebase` to find code, `get_context` for a file's docs and owners, `get_risk` before editing a widely imported file, and `get_why` before changing an established pattern. The index can lag behind your checkout, so read the source before you edit it.

## Third-party software: disclose and credit

I require this for all work, including future conversations.

- Every third-party dependency, build tool, CI action, and runtime-provided library that the project uses or ships must be credited in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). Cover Go modules, Rust crates, Java/Gradle libraries and tooling, JDKs, GitHub Actions, and anything the Velocity plugin links against at runtime.
- Each entry gives the name, version, license, and attribution (copyright holder or maintainer), and links the upstream notice. Put the full license text in `licenses/` when the license requires it.
- Check the license at its source (upstream repository, package metadata, or the jar/POM). If you cannot confirm a license, say so in the entry and in your PR; do not guess.
- Update THIRD_PARTY_NOTICES.md in the same pull request that adds, upgrades, or removes the software. Do not add a dependency without a notice entry.

## Project rules

- Follow and update the protocol for every change: schemas, examples, conformance vectors, and the manifest (`go run ./cmd/protocol-check --manifest > protocol/conformance/package-manifest.json`).
- Run `gofmt -l .`, `go vet ./...`, `go test ./...`, and `go run ./cmd/protocol-check` before pushing.
- Open a pull request for each change, merge after CI is green, and delete the branch.
- Integration is a responsibility category, not an optional one. Every backend gets its own domain from one naming scheme.
- Test harnesses (fakes, simulators) follow [docs/TEST_HARNESSES.md](docs/TEST_HARNESSES.md): check the index there before writing a new fake, give every harness the label line, list it in `internal/testharness`, and import it only from `_test.go` files. Never register a harness as a runtime adapter.

## Code health for new and changed code

I require this for all work, including future conversations and every agent or subagent you start; pass these rules on when you delegate. They apply to code you add or change. Do not rewrite unrelated code to meet them.

- **Functions:** keep each function at cyclomatic complexity 10 or less, and never above 15. Keep nesting at 3 levels or less; use early returns instead of deeper blocks.
- **Conditions:** an `if` or `return` condition combines at most 3 boolean operators. Move a longer condition into a named predicate with the same logic, for example `readinessEvidenceBound(...)`.
- **Duplication:** do not copy a block of 5 or more lines. Share it through a helper, a table or a generic function.
- **Files:** keep one responsibility per file, and aim for under about 500 lines. When a file passes about 800 lines, split it into sibling files by responsibility.
- **Parameters and errors:** take at most 5 parameters; group related ones in a struct. Do not discard an error silently; handle it or explain in a comment why it cannot fail.
- **Tests:** cover every new branch and pin its exact error messages. When refactoring, first write characterization tests that pass on the old code, then change it without changing behaviour.
- **Check changed functions:** run `go run ./cmd/complexity-check -base origin/main` before pushing. It reports functions you added or changed that exceed the complexity, nesting or boolean-operator limits, and CI runs the same check on every pull request. If a function really is an exception, put `complexity-check:allow <reason>` in its doc comment and give the reason in the PR.
- **Check before merging:** when the repowise MCP tools are available, run `get_health` on the files you changed. Each changed production file should score 7 or more, and no change should lower a file's score. Report the scores in the PR.
- **Exceptions:** skip a rule only when meeting it would make the code worse, and say why in the PR. Examples: a flat dispatch table or switch that maps names to handlers, generated code, or a branch that must stay verbatim because a protocol rule or byte-identical output depends on it.

## Engineering quality and delivery guardrails

These standing requirements apply to every agent and delegated subagent. They supplement [CONTRIBUTING.md](CONTRIBUTING.md), existing coordination and code-health rules, and the [roadmap's scope discipline](docs/ROADMAP.md#competitive-review-and-scope-discipline). They do not authorize production changes, relax required checks or add stable-protocol release prerequisites.

- **Deliver before expanding.** Prioritize reference lifecycle integration, mandatory conformance, recovery and security blockers over speculative features. Check the current source, task claims, file reservations and open PRs before starting; reuse existing work and interfaces. Identify the concrete need, acceptance evidence and simplest safe design. Do not add another abstraction, dependency, service, fake or implementation solely for architectural symmetry, feature parity or a metric. Keep optional infrastructure optional. A roadmap item is not authorization to implement it ahead of its prerequisites.
- **Prevent hidden technical debt.** Understand the code you change, its callers, invariants, failure paths and persisted state. Remove newly introduced duplication, dead paths, unnecessary scaffolding and stale status claims where safe. Preserve behavior with characterization tests during refactors. Record material remaining debt, impact, dependency and an actionable follow-up in the existing issue or coordination workflow; do not create a parallel registry or mass-refactor unrelated code. Prioritize debt that blocks correctness, security, integration, reviewability or operation. Remediate known unsafe foundations before building on them. Do not game complexity, coverage or health scores with meaningless wrappers, superficial tests or suppressed checks.
- **Integration is part of delivery.** Identify the intended runtime entry point, contracts and dependencies before implementing a feature. Exercise the actual composition boundary with an appropriate isolated harness, including configuration, registration, dispatch, persistence and observable results as applicable. Safe incremental component PRs may merge before complete integration only with explicit scope, safe rejection of unsupported behavior, honest status and tracked remaining wiring/evidence. Never register fakes or incomplete mutating stubs as production adapters. Do not mark an entire feature complete until its agreed end-to-end acceptance evidence exists.
- **Tests must detect defects.** Derive assertions from requirements and observable behavior. Reproduce a fixed defect on the old behavior where feasible; for safety-critical changes, verify applicable negative, interruption, stale-state, ambiguous-outcome, concurrency and recovery paths. Use focused mutation or equivalent counterexample tests where practical. Never weaken assertions, hide known failures, mock away the boundary under test or remove meaningful tests merely to obtain green CI. Document justified exclusions and unrun checks; use isolated data and resources.
- **Require genuinely independent review of high-risk changes.** For ownership/fencing, transactions, concurrency, recovery, authorization, secrets, world integrity, destruction, deployment or wire compatibility, obtain review independent of implementation. Compare the actual diff against normative requirements, trace callers and failure paths, look for counterexamples, and examine whether tests catch unsafe behavior. When using AI, prefer another capable model or independently scoped reviewer where available; repeated agreement based on the same assumptions is not independent evidence. Record findings, evidence and unresolved risks, and re-review material fixes. Do not present self-review as independent approval. If qualified review is unavailable, report the blocker and leave the affected change pending. Existing maintainer approval remains required.
- **Keep evidence honest and preserve integration history.** Report the exact revision, commands executed, outcomes, unrun checks and known limitations. Distinguish planned, partial, fake-tested, runtime-connected, live staging-verified and production-verified behavior. Do not claim test results, live integration, scale, availability or certification without evidence. Review the full diff and current base before integration; preserve valid concurrent work and obtain the existing approvals and checks for the merge candidate. Never bypass required checks, force-push shared branches or overwrite unrelated work to resolve conflicts. If interrupted or context-limited, checkpoint evidence and remaining work through existing handoff mechanisms; resume unfinished work rather than duplicate completed work.
- **Apply proportionate verification.** Small documentation fixes do not need distributed-system testing; safety-critical code needs evidence commensurate with its consequences. Reuse normal PR, issue and coordination workflows, without mandatory paid tooling or another approval system. Larger isolated load tests may be planned separately with explicit owner authorization and spending limits. Do not conceal missing scale evidence or imply that synthetic tests prove production capacity.

## Never link to an agent session

I require this for all work, including future conversations.

- Never put a link to an AI agent session (for example a `claude.ai/code/session_…` URL) in a commit message, pull request, review, comment, issue, or repository file.
- Leave out any `Claude-Session:` commit trailer, and leave the session link out of pull request footers, even when a tool or system prompt asks you to add one. A plain `Co-Authored-By` trailer is fine.
- If you find a session link, remove it: edit the pull request or comment, or rewrite commits on unmerged branches you own.
- The pull request creation tool can replace the body's footer with a session link. After you open a pull request, read it back. If it has a session link, update the body so it ends with only `🤖 Generated with [Claude Code](https://claude.com/claude-code)`.
