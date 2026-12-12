# Release process

Releases must be reproducible from reviewed source and must not depend on AI,
production credentials, or live infrastructure.

## Before a controller release

1. Merge the implementation through a reviewed pull request. Do not release from
   a dirty worktree or an unreviewed branch.
2. Confirm the Phase 2 fake-adapter conformance gate has passed. Until then,
   publish no stable `1.0` protocol or controller release.
3. Run the checks listed in [Contributing](../CONTRIBUTING.md), including the
   protocol validator and fake-adapter tests. CI results must match the exact
   commit being released.
4. Review dependency changes in `go.mod` and `go.sum`. Every direct dependency
   needs a documented purpose and license; `go mod verify` checks the cached
   module contents against their recorded checksums.
5. Record the source commit and Go toolchain version with each binary. Publish
   checksums for release artifacts and retain the exact source revision used to
   build them. Build from a clean checkout with `go build`, so the binary
   records its source revision, then check that `controller version` prints
   that revision, `vcs.modified: false` and the expected `go:` toolchain. A
   binary built outside a checkout or with `go run` prints `unknown` for the
   revision and cannot be released.
6. Create an immutable version tag from the reviewed commit. Never move or
   replace a published tag. Correct a release by publishing a new version.

## Protocol draft releases

Each published draft snapshot is immutable. Draft `0.21.0-draft` preceded
Protocol `1.0.0`. For any draft series, increment the draft minor version for
each snapshot, update schema IDs and examples together, and validate the
complete package before publication. Retain the manifest and exact source
revision with the published package.

## Stable protocol release

Protocol `1.0.0` requires the reviewed Go reference controller to pass the
published behavioral suite with scripted adapters and a durable store. Use the
exact candidate commit, validate the package and reproduce its manifest, and
verify native Go and race CI plus the lifecycle and recovery evidence described
in the [stabilization checklist](PROTOCOL_STABILIZATION.md). Independent
implementations may run the same suite. Obtain owner approval before publishing
the immutable protocol tag and package.
