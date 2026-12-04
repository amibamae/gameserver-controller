# AI Use and Development Transparency

**Status:** Public project disclosure  
**Last reviewed:** 2026-12-04

## Why I disclose this

AI coding agents write most of this project. I direct the work, make the design decisions, and decide what ships. If you evaluate, use, or contribute to open-source software, you should know where AI is involved and what role it will have in the finished product.

I do not want AI use hidden, overstated, or mistaken for a dependency of the controller itself.

## How much AI is used

AI coding agents have written most of this project under my direction, including controller code, tests, protocol artifacts, the Velocity plugin, CI, and documentation.

### What the merged history can attribute

Snapshot: December 4, 2026, at [`main` commit `1239a90`](https://github.com/amibamae/gameserver-controller/commit/1239a900863662afd3058c7b993c920ad52e1798). GitHub recorded **484 PRs merged into `main`** at the time of the audit. The table counts the **481** whose merge commits were reachable from the snapshot. Three historical merges were not reachable and are not included in the breakdown.

| Recorded marker | Merged PRs |
|---|---:|
| OpenAI Codex: `codex/…` head branch | 273 |
| Anthropic Claude Code: `claude/…` head branch | 147 |
| Anthropic Claude Code: explicit credit on a PR outside the three tool-prefixed branch groups | 12 |
| OpenCode: `opencode/…` head branch | 3 |
| Dependency-bot PRs without one of the markers above | 4 |
| Other or not attributable from the public record | 42 |
| **Total** | **481** |

This is a count of **recorded markers on merged PRs**, not a percentage of code written, time spent, or work done by each tool. Each PR appears once. The branch prefix takes precedence in the table; on other branches, explicit generated-with credit in the PR description or a matching co-author trailer on its merge commit can identify a tool. A branch can be handed off between tools, a squash merge can hide individual commits, and reviewing, testing, local work, and unmerged PRs are not counted. An OpenCode branch name does not identify the underlying model, including Qwen. An unattributed PR is not necessarily human-only.

Examples of merged work include Codex's [workflow result validation tests (#530)](https://github.com/amibamae/gameserver-controller/pull/530), Claude Code's [offline-backup destroy rule (#528)](https://github.com/amibamae/gameserver-controller/pull/528) and [real SSH handoff checks in CI (#529)](https://github.com/amibamae/gameserver-controller/pull/529), and OpenCode-prefixed work on [Wasabi storage integration (#472)](https://github.com/amibamae/gameserver-controller/pull/472) and [retained operation-key retries (#507)](https://github.com/amibamae/gameserver-controller/pull/507).

As a separate cross-check, **224 of 877 non-merge commits** reachable from the snapshot contain a `Co-Authored-By: Claude …` trailer. This is a different unit from PRs and should not be added to the table. I found no matching Codex or OpenCode trailers; neither the absence of trailers nor the Git author field reliably shows who did the work.

To refresh this audit, paginate GitHub's closed PRs, select records with a non-null `merged_at` and base branch `main`, and check whether each `merge_commit_sha` is an ancestor of the chosen snapshot (`git merge-base --is-ancestor <merge-sha> <snapshot>`). Group by the PR's head branch and explicit credit as described above. For the separate commit counts:

```bash
git rev-list --no-merges --count <snapshot>
git rev-list --no-merges --count -i --grep='^Co-Authored-By: Claude' <snapshot>
```

### Local branch activity, counted separately

On December 4, 2026, I also counted distinct local branch names across five project Git checkouts after branch cleanup, plus live branch heads on GitHub:

| Tool prefix | Distinct local branch names | Live GitHub branch heads |
|---|---:|---:|
| `codex/` | 116 | 0 |
| `claude/` | 28 | 4 |
| `opencode/` | 44 | 4 |

I use the `opencode/` prefix for branches created by OpenCode. The three OpenCode-prefixed merges above do **not** mean OpenCode worked on only three branches. This branch inventory includes retained work whether or not it was merged, and omits branches that had already been deleted. Several names may point to the same commit; a branch name alone does not establish how much work was done, which model ran, or whether the branch shipped. A branch removed from GitHub after merge still counts in the historical PR audit above.

## What AI does and what I do

The agents:

- Write code, tests, protocol files, and docs, and run the repository's checks (`gofmt`, `go vet`, `go test`, `protocol-check`, and the Rust checks).
- Plan and order work, open pull requests, and rebase branches.
- Merge their own pull requests once CI is green, in sessions where I have authorized that.
- Hand work to each other through [AGENT_HANDOFF.md](AGENT_HANDOFF.md) when a session ends.
- Follow the standing instructions in [CLAUDE.md](../CLAUDE.md), including crediting every third-party dependency in [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md).

I:

- Choose what to build, set the requirements, and make the design decisions the agents ask about.
- Authorize merges, force-pushes, and anything that touches live systems.
- Run live validation against real providers myself (a real Velocity proxy, a Cloudflare staging zone, Vultr billing).

Automated checks and CI are the main gate on AI-written changes. Not every line has had a separate line-by-line human review. AI output is not automatically correct, and I remain responsible for the code, its security and licensing, and the direction of the project.

## AI will never be required

AI will never be required to build, install, configure, operate, maintain, or use this project.

The controller must work as ordinary software. Its core must not depend on an AI model or provider, an AI API key, an external AI service, a paid AI subscription, or network access to an AI service.

Provisioning, backup, restore, health checks, updates, staging, routing, and rollback must use deterministic, testable software, documented interfaces, and explicit operator policy. They must continue to work when AI services are unavailable.

I may use AI as a development aid. It will not become a required development tool, build dependency, runtime dependency, or operations service. Any future AI experiment, if I consider one, must remain optional, separately documented, and removable without affecting core behavior.

## Challenge AI-assisted work

I am open to simplifying or replacing AI-assisted designs and implementations with independently developed, conventional code. I expect proof-of-concept work to change as people review and test it.

If an AI-assisted approach is unnecessarily complex, hard to maintain, insecure, or poorly understood, I would rather replace it than keep it because it was quick to draft.

You can help by reviewing the architecture, proposing simpler implementations, replacing prototypes with tested code, identifying needless dependencies or abstractions, and improving docs so people can understand decisions without AI tools.

The goal is maintainable open-source software, not maximizing AI use.

## Human review and accountability

Plausible output is not verified output. Before maintainers accept AI-assisted code or designs, they must review and validate them. Depending on the change, that means:

- Understanding the behavior well enough to maintain it.
- Reviewing security, privacy, licensing, and dependency effects.
- Adding or updating tests.
- Exercising failure paths and destructive-action safeguards.
- Checking compatibility and documenting limits.
- Keeping secrets, private data, and unapproved third-party material out of the repository.

Some of these steps are not yet done for every AI-written change; see [What AI does and what I do](#what-ai-does-and-what-i-do). AI agents may merge their own pull requests after CI passes when I have authorized it. They do not approve their own pull requests through review, and they do not publish a release or protocol tag without my explicit go-ahead.

## Contributors and AI

You do not need to use AI to contribute. Work written without AI assistance is equally welcome.

If AI materially helped with your contribution, you are encouraged to say which parts it assisted with and what you reviewed or tested. This supports transparency. It does not stigmatize AI-assisted work or replace ordinary code review.

All contributions follow the project’s licensing, security, testing, and review requirements in [CONTRIBUTING.md](../CONTRIBUTING.md).

## Ongoing commitment

The no-AI-requirement commitment is a standing project principle. I will keep this page reasonably current as development practices change.

Before adding an optional AI experiment or integration, maintainers must identify and document it. Where relevant, it must be off by default and designed so that removing AI services cannot impair the controller’s core behavior.

AI currently writes most of the project. It will never be required to develop, build, install, configure, operate, maintain, or use the project. The software should remain open, understandable, and independently operable, and I welcome better human-designed and tested replacements for AI-assisted work.
