# Third-party notices

For source or binary distributions that include a component below, include this file and its linked license and attribution material with the distribution. Go module versions match [go.mod](go.mod). Test-only modules recorded only in go.sum are omitted because their source is not vendored or linked into project binaries. The repository's AGPL-3.0 license does not replace the separate terms attached to these components.


## Python 3 interpreter (optional observability runtime)

- **Component:** Python 3, supplied by the system's Debian `python3` package and by the GitHub Actions Ubuntu runner. The optional VictoriaLogs forwarding scripts and Homelable topology helper use only Python's standard library; Python's runtime is **not bundled or vendored** in GSC.
- **Version:** the supported Python 3 version selected by the target Debian distribution / GitHub runner, rather than a fixed version shipped with this project. Check the installed distro package before deployment.
- **License:** Python Software Foundation License Version 2 (PSF-2.0) and applicable historical notices bundled with the runtime; see [official Python licensing and attribution](https://docs.python.org/3/license.html) and [CPython license file](https://github.com/python/cpython/blob/main/LICENSE).
- **Attribution:** Copyright © Python Software Foundation and contributors. The distribution packages retain their own notices. GSC is not distributing the interpreter in this repository.

## Optional observability services and host tools (not bundled)

The optional VictoriaLogs and Homelable follow-up adds only project-owned Python,
Go, shell, documentation, and systemd *unit templates*. No VictoriaLogs or
Homelable binary, Python package, systemd binary, or upstream source code is
copied, linked, vendored, or shipped by the controller. These integrations
remain disabled by default. Versions of operator-deployed services and system
tools are selected by the operator or by the host OS, not pinned by GSC.
The upstream license files linked below were checked on 2026-11-23. No new
third-party dependency or bundled upstream material was added by the lifecycle
reconciliation and collector recovery fixes.

- **VictoriaLogs Community Edition** ([upstream](https://github.com/VictoriaMetrics/VictoriaLogs),
  [license](https://github.com/VictoriaMetrics/VictoriaLogs/blob/master/LICENSE)):
  Apache License 2.0; Copyright 2019–2026 VictoriaMetrics, Inc.
  This is a separately installed optional *server*, accessed via its HTTPS
  ingestion API. An Enterprise edition is also offered under separate terms;
  an operator choosing it must check that edition's applicable agreement.
- **Homelable** ([upstream](https://github.com/Pouzor/homelable),
  [license](https://github.com/Pouzor/homelable/blob/main/LICENSE)):
  MIT License; Copyright (c) 2026 Remy Jardinet. This is a separately
  installed optional *server*, accessed via its authenticated HTTP API.
- **systemd, systemctl, journald, journalctl** ([upstream](https://github.com/systemd/systemd),
  [licensing notes](https://github.com/systemd/systemd/blob/main/LICENSES/README.md)):
  host OS utilities used for optional timers, journald reads, and systemd
  credential delivery. The systemd project is generally LGPL-2.1-or-later,
  with per-file exceptions described upstream; Copyright the systemd
  contributors, including Lennart Poettering and Kay Sievers. Supplied by
  the operating system rather than distributed in the GSC repository.
- **POSIX /bin/sh**: the optional one-shot topology wrapper uses the
  operating system's shell. The executable and its exact license depend on
  the operator's chosen OS and shell package; GSC does not bundle a shell.

The optional Python scripts use **only the standard library** and the
already-documented OS-provided Python 3 interpreter above. No Python wheel,
new Go module, container image, or new CI action was added. The GSC-owned
service/timer example files are not copies of upstream files and follow the
repository's own [LICENSE](LICENSE).

**Distribution boundary:** mere API interoperability with these separately
installed services does not include their binaries in a GSC distribution.
If future packaging ships VictoriaLogs, Homelable, systemd, or a Python runtime,
re-check the exact version's licenses and notices and add required license
copies to `licenses/` as part of that packaging change.


## AWS SDK for Go v2

The Wasabi storage adapter uses the AWS SDK for Go v2, including its S3 client,
transfer manager, credential provider, and event-stream modules.

### Direct Dependencies (from go.mod)

- Modules and versions: `github.com/aws/aws-sdk-go-v2 v1.49.1`,
  `github.com/aws/aws-sdk-go-v2/credentials v1.21.11`,
  `github.com/aws/aws-sdk-go-v2/feature/s3/manager v1.23.38`,
  `github.com/aws/aws-sdk-go-v2/service/s3 v1.118.1`, and
  `github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream v1.7.30` (indirect), pinned in
  [go.mod](go.mod)

### Transitive Dependencies

These AWS SDK modules are linked into the builds (`go list -deps ./...`). Other
modules in the module graph, such as `config`, `service/sso`, `service/ssooidc`
and `service/sts`, are not linked into any package and are not shipped.

- `github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.16`
- `github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.16`
- `github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.16`
- `github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.28`
- `github.com/aws/aws-sdk-go-v2/service/internal/checksum v1.11.17`
- `github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.16`
- `github.com/aws/aws-sdk-go-v2/service/internal/s3shared v1.20.16`
- `github.com/aws/smithy-go v1.29.0`

All AWS SDK for Go v2 components are licensed under **Apache License 2.0**.

- Upstream: [AWS SDK for Go v2](https://github.com/aws/aws-sdk-go-v2)
- License: Apache License 2.0
- Copyright: Copyright 2015 Amazon.com, Inc. or its affiliates. All Rights Reserved. Copyright 2014-2015 Stripe, Inc.
- Full license: [licenses/aws-sdk-go-v2-LICENSE](licenses/aws-sdk-go-v2-LICENSE)
- Upstream notice: [licenses/aws-sdk-go-v2-NOTICE](licenses/aws-sdk-go-v2-NOTICE)

## bbolt

The embedded operation store uses [bbolt](https://github.com/etcd-io/bbolt), maintained by the etcd project and derived from Bolt by Ben Johnson.

- Module: `go.etcd.io/bbolt`
- Version: `v1.5.1`, pinned in [go.mod](go.mod)
- License: MIT
- Copyright: Copyright (c) 2013 Ben Johnson
- Full upstream notice: [licenses/bbolt-LICENSE](licenses/bbolt-LICENSE)

## CI and build tooling

These run in GitHub Actions workflows and are not distributed with the project or its binaries.

### GitHub Actions Workflows

All GitHub Actions used in [.github/workflows/](.github/workflows/) are MIT licensed:

- **GitHub Actions** (all MIT, Copyright (c) 2018 GitHub, Inc. and contributors): [`actions/checkout@v7` and `@v4`](https://github.com/actions/checkout), [`actions/setup-go@v7` and `@v5`](https://github.com/actions/setup-go), [`actions/setup-java@v6`](https://github.com/actions/setup-java). Text: [licenses/github-actions-LICENSE](licenses/github-actions-LICENSE).

- **Cross-platform GitHub Action** (MIT): [cross-platform-actions/action v1.8.0](https://github.com/cross-platform-actions/action/tree/30cde56b87a128507bebea9531205087890ee360) boots disposable FreeBSD guests for optional CI runtime tests. [Upstream license and copyright](https://github.com/cross-platform-actions/action/blob/30cde56b87a128507bebea9531205087890ee360/license). Not bundled with controller releases.

### Runner command-line tools

The [Repowise runtime evidence workflow](.github/workflows/repowise-evidence.yml) uses these tools as preinstalled on the GitHub Actions Ubuntu runner. The version is whatever the runner image provides; this project does not install or distribute them.

- **curl**: curl license (MIT-style), Copyright Daniel Stenberg and contributors ([upstream license](https://github.com/curl/curl/blob/master/COPYING)).
- **jq**: MIT-style license, Copyright (C) 2012 Stephen Dolan ([upstream license](https://github.com/jqlang/jq/blob/master/COPYING)). Checked at the upstream COPYING file in November 2026.

The [Go validation workflow](.github/workflows/go-validation.yml) installs these Ubuntu packages on the runner with `apt-get` so the host-key handoff tests in `internal/pilothandoff` run against a real `sshd`. The version is whatever the runner's Ubuntu 24.04 mirror provides; this project does not distribute them.

- **OpenSSH server (`openssh-server`)** and client (**`openssh-client`**): the OpenSSH license (BSD-style, several parts), Copyright Tatu Ylonen, Markus Friedl, Theo de Raadt, Niels Provos, Dug Song, Damien Miller, and other contributors ([upstream licence](https://github.com/openssh/openssh-portable/blob/master/LICENCE)). Same packages and license as in [OpenSSH (controller host)](#openssh-controller-host).

### Eclipse Temurin JDK 21

Installed by `actions/setup-java` with `distribution: temurin`: GNU GPL v2 with the Classpath Exception, from the Eclipse Adoptium project ([license](https://github.com/adoptium/jdk21u/blob/HEAD/LICENSE)). The JDK is only the build and test toolchain.

### Gradle

**Gradle and Gradle Wrapper 8.14.3**, pinned in [`gradle-wrapper.properties`](plugins/velocity/gradle/wrapper/gradle-wrapper.properties): Apache-2.0, by Gradle Inc. ([upstream license](https://github.com/gradle/gradle/blob/v8.14.3/LICENSE), [license text](licenses/gradle-LICENSE)).

## Debian packages installed on pilot VMs

The [VM bootstrap](scripts/bootstrap/minecraft-debian.sh.tmpl) installs these Debian packages on each new pilot VM with `apt-get`. They come from the VM's Debian mirror at install time, so the version is whatever that Debian release provides. This project does not distribute them. Licenses were checked in the packages' Debian copyright files in November 2026, using the Ubuntu 24.04 builds of the same upstream packages.

- **ca-certificates**: MPL-2.0 for the certificate data, GPL-2+ for the packaging scripts.
- **curl**: curl license (MIT-style), Copyright Daniel Stenberg and contributors.
- **fail2ban**: GPL-2+, Copyright Cyril Jaquier and contributors.
- **OpenJDK 25 JRE (`openjdk-25-jre-headless`)**: GPL-2 with the Classpath Exception, from the OpenJDK project. Checked in the `openjdk-21` package's copyright file, whose upstream license is the same.
- **OpenSSH server (`openssh-server`)** and client (**`openssh-client`**): the OpenSSH license (BSD-style, several parts), Copyright Tatu Ylonen, Markus Friedl, Theo de Raadt, Niels Provos, Dug Song, Damien Miller, and other contributors.
- **rclone**: MIT (Expat), Copyright Nick Craig-Wood and contributors. It restores and syncs the world data with Wasabi.
- **rsync**: GPL-3 with an exception for linking OpenSSL and xxhash, Copyright Andrew Tridgell, Wayne Davison, and others.
- **sudo**: ISC, Copyright Todd C. Miller.
- **ufw**: GPL-3, Copyright Canonical Ltd.

## github.com/dlclark/regexp2

- Version: `v1.12.0`, pinned in [go.mod](go.mod)
- Upstream: [github.com/dlclark/regexp2](https://github.com/dlclark/regexp2/tree/v1.12.0)
- License: MIT
- Copyright: Doug Clark
- Full license: [licenses/regexp2-LICENSE](licenses/regexp2-LICENSE)

## github.com/gowebpki/jcs

The Go implementation of the RFC 8785 JSON Canonicalization Scheme, used for request fingerprints and protocol conformance checks.

- Module: `github.com/gowebpki/jcs`
- Version: `v1.0.2`, pinned in [go.mod](go.mod) and [go.sum](go.sum)
- Upstream: [github.com/gowebpki/jcs](https://github.com/gowebpki/jcs/tree/v1.0.2)
- License: Apache License 2.0
- Copyright notices in the upstream Go source: Copyright 2021-2026 Bret Jordan and Benedikt Thoma; Copyright 2006-2019 WebPKI.org
- Original-work credit: The upstream README credits Anders Rundgren as the creator of the original JCS implementation and says this Go fork was made with his permission.
- Full license: [licenses/gowebpki-jcs-LICENSE](licenses/gowebpki-jcs-LICENSE)
- Upstream NOTICE file: none at `v1.0.2`

Include this notice and the full Apache 2.0 license with source or binary distributions that contain this module. Preserve upstream copyright notices when copying or modifying its source.

## github.com/santhosh-tekuri/jsonschema/v6

- Version: `v6.0.3`, pinned in [go.mod](go.mod)
- License: Apache License 2.0
- Upstream source: [github.com/santhosh-tekuri/jsonschema](https://github.com/santhosh-tekuri/jsonschema/tree/v6.0.3)
- Full license: [licenses/jsonschema-LICENSE](licenses/jsonschema-LICENSE)

## go.yaml.in/yaml.v3

The YAML v3 implementation for Go, indirect dependency of `gopkg.in/yaml.v3`.

- Version: `v3.0.5`, pulled in via `gopkg.in/yaml.v3`
- Upstream: [go-yaml/yaml](https://github.com/go-yaml/yaml/tree/v3.0.1)
- License: MIT and Apache License 2.0; see the upstream license for file-level scope
- Copyright notices: Canonical Ltd and Kirill Simonov, as stated in the upstream license
- Full license: [licenses/yaml-LICENSE](licenses/yaml-LICENSE)
- Upstream NOTICE: [licenses/yaml-NOTICE](licenses/yaml-NOTICE)

Preserve both the license and NOTICE when distributing a build that includes this module.

## Go runtime and standard library

Built Go executables include the Go runtime and the standard-library packages they use.

### Go 1.26 Runtime

- Language version: Go 1.26.0, as set in [go.mod](go.mod)
- License: Go license (BSD-style)
- Copyright: Copyright 2009 The Go Authors
- Full upstream notice: [licenses/go-LICENSE](licenses/go-LICENSE)

When distributing binaries containing Go runtime or standard-library code, reproduce the copyright notice, license conditions, and disclaimer in the documentation or other materials provided with the distribution. See [the upstream Go license](https://go.dev/LICENSE).

### golang.org/x/sys

- Version: `v0.51.0`, pinned in [go.mod](go.mod)
- Upstream: [golang.org/x/sys](https://github.com/golang/sys/tree/v0.51.0)
- License: BSD 3-Clause
- Copyright: Copyright 2009 The Go Authors
- The pinned upstream license text matches [licenses/go-LICENSE](licenses/go-LICENSE) exactly; include that full text for x/sys as well.

### golang.org/x/text

- Version: `v0.42.0`, pinned in [go.mod](go.mod)
- Upstream: [golang.org/x/text](https://github.com/golang/text/tree/v0.42.0)
- License: BSD 3-Clause
- Copyright: Copyright (c) 2009 The Go Authors. All rights reserved.
- Full license: [licenses/x-text-LICENSE](licenses/x-text-LICENSE)

## gopkg.in/yaml.v3

Direct dependency used for configuration parsing:

- Version: `v3.0.1`, pinned in [go.mod](go.mod)
- Upstream: [go-yaml/yaml](https://github.com/go-yaml/yaml/tree/v3.0.1)
- License: MIT and Apache License 2.0; see the upstream license for file-level scope
- Copyright notices: Canonical Ltd and Kirill Simonov, as stated in the upstream license
- Full license: [licenses/yaml-LICENSE](licenses/yaml-LICENSE)
- Upstream NOTICE: [licenses/yaml-NOTICE](licenses/yaml-NOTICE)

Preserve both the license and NOTICE when distributing a build that includes this module.

## OpenAPI Initiative OAS 3.2 schema resources

The four JSON resources in `cmd/protocol-check/openapi-schema/` are byte-for-byte copies of files from the [OpenAPI Initiative publication repository at commit 99da7018fa1a7768a9c5873e072f7fbc5924a7d3](https://github.com/OAI/spec.openapis.org/tree/99da7018fa1a7768a9c5873e072f7fbc5924a7d3/oas/3.2). They are licensed under Apache License 2.0. The full license is included at [cmd/protocol-check/openapi-schema/LICENSE.txt](cmd/protocol-check/openapi-schema/LICENSE.txt). The upstream repository has no NOTICE file at that revision.

- `oas-3.2-dialect-2026-02-26.json` corresponds to upstream `oas/3.2/dialect/2026-02-26`.
- `oas-3.2-meta-2026-02-26.json` corresponds to upstream `oas/3.2/meta/2026-02-26`.
- `oas-3.2-schema-2026-08-30.json` corresponds to upstream `oas/3.2/schema/2026-08-30`.
- `oas-3.2-schema-base-2026-08-30.json` corresponds to upstream `oas/3.2/schema-base/2026-08-30`.

## OpenSSH (controller host)

`gsc-pilot handoff` runs the host's OpenSSH client (`ssh` and `ssh-keyscan`) to verify and set up new VMs. It is provided by the operating system (Debian package `openssh-client`) and is not distributed by this project. The tests also start the host's `sshd` when it is installed.

- License: the OpenSSH license (BSD-style, several parts), checked in the Debian package's copyright file in November 2026
- Copyright: Tatu Ylonen, Markus Friedl, Theo de Raadt, Niels Provos, Dug Song, Damien Miller, and other contributors
- Upstream: [openssh-portable LICENCE](https://github.com/openssh/openssh-portable/blob/master/LICENCE)

## Git (developer host)

The coordination CLI (`cmd/coordination`) runs the host's `git worktree list --porcelain` to find the main worktree's `COORDINATION/` directory when neither `--dir` nor `$GSC_COORDINATION_DIR` is given. Its tests also run `git init`, `git commit` and `git worktree add` in temporary directories. Git is provided by the operating system or the developer's Git installation and is not distributed, linked or vendored by this project.

- License: GNU General Public License version 2 only, as stated in Git's COPYING file (checked at the upstream file in November 2026); some bundled parts carry their own compatible licenses
- Copyright: Linus Torvalds, Junio C Hamano, and the Git contributors
- Upstream: [git COPYING](https://github.com/git/git/blob/master/COPYING)

## Rust conformance consumer (`conformance-rs`)

[`conformance-rs`](conformance-rs) is an optional, independent test tool that runs in CI. It is not shipped with the controller and no binary is distributed, so these crates are not redistributed by this project. Versions match [conformance-rs/Cargo.lock](conformance-rs/Cargo.lock). Licenses are as declared in each crate's published metadata and checked against the license files in the published crate. `cargo test` in `conformance-rs` fails if a crate in the lockfile is missing from this table. Where a crate offers a choice of licenses, the project may use any of them.

The build uses the Rust toolchain (rustc and cargo, MIT OR Apache-2.0, by the Rust Project) installed on the CI runner.

| Crate | Version | License | Authors | Source | Notes |
|---|---|---|---|---|---|
| `ahash` | 0.8.17 | MIT OR Apache-2.0 | Tom Kaitchuck | [source](https://github.com/tkaitchuck/ahash) |  |
| `aho-corasick` | 1.1.5 | Unlicense OR MIT | Andrew Gallant | [source](https://github.com/BurntSushi/aho-corasick) |  |
| `allocator-api2` | 0.2.21 | MIT OR Apache-2.0 | Zakarum | [source](https://github.com/zakarumych/allocator-api2) |  |
| `autocfg` | 1.5.1 | Apache-2.0 OR MIT | Josh Stone | [source](https://github.com/cuviper/autocfg) |  |
| `bit-set` | 0.8.0 | Apache-2.0 OR MIT | Alexis Beingessner | [source](https://github.com/contain-rs/bit-set) |  |
| `bit-vec` | 0.8.0 | Apache-2.0 OR MIT | Alexis Beingessner | [source](https://github.com/contain-rs/bit-vec) |  |
| `bitflags` | 2.13.2 | MIT OR Apache-2.0 | The Rust Project Developers | [source](https://github.com/bitflags/bitflags) |  |
| `block-buffer` | 0.12.1 | MIT OR Apache-2.0 | RustCrypto Developers | [source](https://github.com/RustCrypto/utils) |  |
| `borrow-or-share` | 0.2.4 | MIT-0 | Scallop Ye | [source](https://github.com/yescallop/borrow-or-share) |  |
| `bumpalo` | 3.20.3 | MIT OR Apache-2.0 | Nick Fitzgerald | [source](https://github.com/fitzgen/bumpalo) | non-Linux targets only; not built in CI |
| `bytecount` | 0.6.9 | Apache-2.0/MIT | Andre Bogus, Joshua Landau | [source](https://github.com/llogiq/bytecount) |  |
| `cfg-if` | 1.0.5 | MIT OR Apache-2.0 | Alex Crichton | [source](https://github.com/rust-lang/cfg-if) |  |
| `const-oid` | 0.10.3 | Apache-2.0 OR MIT | RustCrypto Developers | [source](https://github.com/RustCrypto/formats) |  |
| `cpufeatures` | 0.3.1 | MIT OR Apache-2.0 | RustCrypto Developers | [source](https://github.com/RustCrypto/utils) |  |
| `crypto-common` | 0.2.2 | MIT OR Apache-2.0 | RustCrypto Developers | [source](https://github.com/RustCrypto/traits) |  |
| `data-encoding` | 2.11.1 | MIT | see repository | [source](https://github.com/ia0/data-encoding) |  |
| `digest` | 0.11.3 | MIT OR Apache-2.0 | RustCrypto Developers | [source](https://github.com/RustCrypto/traits) |  |
| `email_address` | 0.2.9 | MIT | Simon Johnston | [source](https://github.com/johnstonskj/rust-email_address) |  |
| `equivalent` | 1.0.3 | Apache-2.0 OR MIT | see repository | [source](https://github.com/indexmap-rs/equivalent) |  |
| `fancy-regex` | 0.21.0 | MIT | Raph Levien, Robin Stocker, Keith Hall | [source](https://github.com/fancy-regex/fancy-regex) |  |
| `fluent-uri` | 0.4.1 | MIT | Scallop Ye | [source](https://github.com/yescallop/fluent-uri-rs) |  |
| `foldhash` | 0.2.0 | Zlib | Orson Peters | [source](https://github.com/orlp/foldhash) |  |
| `getrandom` | 0.3.4 | MIT OR Apache-2.0 | The Rand Project Developers | [source](https://github.com/rust-random/getrandom) |  |
| `getrandom` | 0.4.4 | MIT OR Apache-2.0 | The Rand Project Developers | [source](https://github.com/rust-random/getrandom) | non-Linux targets only; not built in CI |
| `hashbrown` | 0.17.1 | MIT OR Apache-2.0 | see repository | [source](https://github.com/rust-lang/hashbrown) |  |
| `heck` | 0.5.0 | MIT OR Apache-2.0 | see repository | [source](https://github.com/withoutboats/heck) |  |
| `hybrid-array` | 0.4.15 | MIT OR Apache-2.0 | RustCrypto Developers | [source](https://github.com/RustCrypto/hybrid-array) |  |
| `itoa` | 1.0.19 | MIT OR Apache-2.0 | David Tolnay | [source](https://github.com/dtolnay/itoa) |  |
| `js-sys` | 0.3.107 | MIT OR Apache-2.0 | The wasm-bindgen Developers | [source](https://github.com/wasm-bindgen/wasm-bindgen/tree/master/crates/js-sys) | non-Linux targets only; not built in CI |
| `jsonschema` | 0.66.1 | MIT | Dmitry Dygalo | [source](https://github.com/Stranger6667/jsonschema) |  |
| `jsonschema-graph` | 0.66.1 | MIT | Dmitry Dygalo | [source](https://github.com/Stranger6667/jsonschema) | no license file in the published crate; license from crate metadata |
| `jsonschema-regex` | 0.66.1 | MIT | Dmitry Dygalo | [source](https://github.com/Stranger6667/jsonschema) | no license file in the published crate; license from crate metadata |
| `jsonschema-value` | 0.66.1 | MIT | Dmitry Dygalo | [source](https://github.com/Stranger6667/jsonschema) | no license file in the published crate; license from crate metadata |
| `libc` | 0.2.191 | MIT OR Apache-2.0 | see repository | [source](https://github.com/rust-lang/libc) |  |
| `lock_api` | 0.4.14 | MIT OR Apache-2.0 | Amanieu d'Antras | [source](https://github.com/Amanieu/parking_lot) |  |
| `memchr` | 2.8.3 | Unlicense OR MIT | Andrew Gallant, bluss | [source](https://github.com/BurntSushi/memchr) |  |
| `micromap` | 0.3.0 | MIT | see repository | [source](https://github.com/yegor256/micromap) |  |
| `num-bigint` | 0.4.8 | MIT OR Apache-2.0 | The Rust Project Developers | [source](https://github.com/rust-num/num-bigint) |  |
| `num-integer` | 0.1.47 | MIT OR Apache-2.0 | The Rust Project Developers | [source](https://github.com/rust-num/num-integer) |  |
| `num-traits` | 0.2.19 | MIT OR Apache-2.0 | The Rust Project Developers | [source](https://github.com/rust-num/num-traits) |  |
| `once_cell` | 1.21.4 | MIT OR Apache-2.0 | Aleksey Kladov | [source](https://github.com/matklad/once_cell) |  |
| `outref` | 0.5.2 | MIT | see repository | [source](https://github.com/Nugine/outref) |  |
| `parking_lot` | 0.12.5 | MIT OR Apache-2.0 | Amanieu d'Antras | [source](https://github.com/Amanieu/parking_lot) |  |
| `parking_lot_core` | 0.9.12 | MIT OR Apache-2.0 | Amanieu d'Antras | [source](https://github.com/Amanieu/parking_lot) |  |
| `percent-encoding` | 2.3.2 | MIT OR Apache-2.0 | The rust-url developers | [source](https://github.com/servo/rust-url) |  |
| `proc-macro2` | 1.0.107 | MIT OR Apache-2.0 | David Tolnay, Alex Crichton | [source](https://github.com/dtolnay/proc-macro2) |  |
| `quote` | 1.0.47 | MIT OR Apache-2.0 | David Tolnay | [source](https://github.com/dtolnay/quote) |  |
| `r-efi` | 5.3.0 | MIT OR Apache-2.0 OR LGPL-2.1-or-later | see repository | [source](https://github.com/r-efi/r-efi) | no license file in the published crate; license from crate metadata; non-Linux targets only; not built in CI |
| `r-efi` | 7.2.0 | MIT OR Apache-2.0 OR LGPL-2.1-or-later | see repository | [source](https://github.com/r-efi/r-efi) | no license file in the published crate; license from crate metadata; non-Linux targets only; not built in CI |
| `redox_syscall` | 0.5.18 | MIT | Jeremy Soller | [source](https://gitlab.redox-os.org/redox-os/syscall) | non-Linux targets only; not built in CI |
| `ref-cast` | 1.0.27 | MIT OR Apache-2.0 | David Tolnay | [source](https://github.com/dtolnay/ref-cast) |  |
| `ref-cast-impl` | 1.0.27 | MIT OR Apache-2.0 | David Tolnay | [source](https://github.com/dtolnay/ref-cast) |  |
| `referencing` | 0.66.1 | MIT | Dmitry Dygalo | [source](https://github.com/Stranger6667/jsonschema) |  |
| `regex` | 1.13.2 | MIT OR Apache-2.0 | The Rust Project Developers, Andrew Gallant | [source](https://github.com/rust-lang/regex) |  |
| `regex-automata` | 0.4.19 | MIT OR Apache-2.0 | The Rust Project Developers, Andrew Gallant | [source](https://github.com/rust-lang/regex) |  |
| `regex-syntax` | 0.8.12 | MIT OR Apache-2.0 | The Rust Project Developers, Andrew Gallant | [source](https://github.com/rust-lang/regex) |  |
| `rustversion` | 1.0.23 | MIT OR Apache-2.0 | David Tolnay | [source](https://github.com/dtolnay/rustversion) |  |
| `ryu-js` | 1.0.4 | Apache-2.0 OR BSL-1.0 (used under Apache-2.0) | David Tolnay, boa-dev | [source](https://github.com/boa-dev/ryu-js) | ECMAScript number formatting for RFC 8785 JCS in `conformance-rs`. License checked in the crate's `Cargo.toml` and `LICENSE-APACHE`. |
| `scopeguard` | 1.2.0 | MIT OR Apache-2.0 | bluss | [source](https://github.com/bluss/scopeguard) |  |
| `serde` | 1.0.229 | MIT OR Apache-2.0 | Erick Tryzelaar, David Tolnay | [source](https://github.com/serde-rs/serde) |  |
| `serde_core` | 1.0.229 | MIT OR Apache-2.0 | Erick Tryzelaar, David Tolnay | [source](https://github.com/serde-rs/serde) |  |
| `serde_derive` | 1.0.229 | MIT OR Apache-2.0 | Erick Tryzelaar, David Tolnay | [source](https://github.com/serde-rs/serde) |  |
| `serde_json` | 1.0.157 | MIT OR Apache-2.0 | see repository | [source](https://github.com/serde-rs/json) |  |
| `sha2` | 0.11.3 | MIT OR Apache-2.0 | RustCrypto Developers | [source](https://github.com/RustCrypto/hashes) |  |
| `smallvec` | 1.16.5 | MIT OR Apache-2.0 | The Servo Project Developers | [source](https://github.com/servo/rust-smallvec) |  |
| `strum` | 0.28.0 | MIT | Peter Glotfelty | [source](https://github.com/Peternator7/strum) |  |
| `strum_macros` | 0.28.0 | MIT | Peter Glotfelty | [source](https://github.com/Peternator7/strum) |  |
| `syn` | 2.0.119 | MIT OR Apache-2.0 | David Tolnay | [source](https://github.com/dtolnay/syn) |  |
| `syn` | 3.0.10 | MIT OR Apache-2.0 | David Tolnay | [source](https://github.com/dtolnay/syn) |  |
| `typenum` | 1.20.1 | MIT OR Apache-2.0 | see repository | [source](https://github.com/paholg/typenum) |  |
| `unicode-general-category` | 1.1.0 | Apache-2.0 | YesLogic Pty. Ltd. | [source](https://github.com/yeslogic/unicode-general-category) |  |
| `unicode-ident` | 1.0.27 | (MIT OR Apache-2.0) AND Unicode-3.0 | David Tolnay | [source](https://github.com/dtolnay/unicode-ident) |  |
| `uuid-simd` | 0.8.0 | MIT | see repository | [source](https://github.com/Nugine/simd) | no license file in the published crate; license from crate metadata |
| `version_check` | 0.9.5 | MIT/Apache-2.0 | Sergio Benitez | [source](https://github.com/SergioBenitez/version_check) |  |
| `vsimd` | 0.8.0 | MIT | see repository | [source](https://github.com/Nugine/simd) | no license file in the published crate; license from crate metadata |
| `wasip2` | 1.0.4+wasi-0.2.12 | Apache-2.0 WITH LLVM-exception OR Apache-2.0 OR MIT | see repository | [source](https://github.com/bytecodealliance/wasi-rs) | non-Linux targets only; not built in CI |
| `wasm-bindgen` | 0.2.130 | MIT OR Apache-2.0 | The wasm-bindgen Developers | [source](https://github.com/wasm-bindgen/wasm-bindgen) | non-Linux targets only; not built in CI |
| `wasm-bindgen-macro` | 0.2.130 | MIT OR Apache-2.0 | The wasm-bindgen Developers | [source](https://github.com/wasm-bindgen/wasm-bindgen/tree/master/crates/macro) | non-Linux targets only; not built in CI |
| `wasm-bindgen-macro-support` | 0.2.130 | MIT OR Apache-2.0 | The wasm-bindgen Developers | [source](https://github.com/wasm-bindgen/wasm-bindgen/tree/main/crates/macro-support) | non-Linux targets only; not built in CI |
| `wasm-bindgen-shared` | 0.2.130 | MIT OR Apache-2.0 | The wasm-bindgen Developers | [source](https://github.com/wasm-bindgen/wasm-bindgen/tree/master/crates/shared) | non-Linux targets only; not built in CI |
| `windows-link` | 0.2.1 | MIT OR Apache-2.0 | see repository | [source](https://github.com/microsoft/windows-rs) | no license file in the published crate; license from crate metadata; non-Linux targets only; not built in CI |
| `wit-bindgen` | 0.57.1 | Apache-2.0 WITH LLVM-exception OR Apache-2.0 OR MIT | Alex Crichton | [source](https://github.com/bytecodealliance/wit-bindgen) | non-Linux targets only; not built in CI |
| `zerocopy` | 0.8.63 | BSD-2-Clause OR Apache-2.0 OR MIT | see repository | [source](https://github.com/google/zerocopy) |  |
| `zerocopy-derive` | 0.8.63 | BSD-2-Clause OR Apache-2.0 OR MIT | see repository | [source](https://github.com/google/zerocopy) |  |
| `zmij` | 1.0.23 | MIT | David Tolnay | [source](https://github.com/dtolnay/zmij) |  |

## Velocity bridge plugin

The [Velocity bridge plugin](plugins/velocity) compiles against the Velocity API and the libraries below. It declares them `compileOnly`, and the running Velocity proxy supplies them at runtime, so the plugin jar bundles no third-party code. Licenses were checked at the sources named here in November 2026.

- **Gson 2.10.1** (`com.google.code.gson:gson`): Apache-2.0, by Google. [LICENSE](https://github.com/google/gson/blob/gson-parent-2.10.1/LICENSE).
- **Guice 6.0.0** (`com.google.inject:guice`, `@Inject` only): Apache-2.0, by Google, per its [parent POM](https://repo1.maven.org/maven2/com/google/inject/guice-parent/6.0.0/guice-parent-6.0.0.pom) and [COPYING](https://github.com/google/guice/blob/6.0.0/COPYING).
- **JUnit 5.11.4** (`org.junit:junit-bom`, `org.junit.jupiter:junit-jupiter`, `org.junit.platform:junit-platform-launcher`, and through them `junit-jupiter-api`, `junit-jupiter-engine`, `junit-jupiter-params`, `junit-platform-commons` 1.11.4 and `junit-platform-engine` 1.11.4): Eclipse Public License 2.0, by the JUnit team ([POM](https://repo1.maven.org/maven2/org/junit/jupiter/junit-jupiter/5.11.4/junit-jupiter-5.11.4.pom)). Used for tests only and not included in the jar.
- **opentest4j 1.3.0** (`org.opentest4j:opentest4j`, through JUnit): Apache-2.0, by the OTA4J team ([POM](https://repo1.maven.org/maven2/org/opentest4j/opentest4j/1.3.0/opentest4j-1.3.0.pom), [ota4j-team/opentest4j](https://github.com/ota4j-team/opentest4j)). Tests only.
- **SLF4J 2.0.17** (`org.slf4j:slf4j-api`): MIT, Copyright (c) 2004-2022 QOS.ch Sarl (Switzerland). [LICENSE.txt](https://github.com/qos-ch/slf4j/blob/v_2.0.17/LICENSE.txt).
- **toml4j 0.7.2** (`com.moandjiezana.toml:toml4j`): MIT, by Moandji Ezana (license named in its [published POM](https://repo1.maven.org/maven2/com/moandjiezana/toml/toml4j/0.7.2/toml4j-0.7.2.pom)).
- **Velocity API**: `com.velocitypowered:velocity-api:3.4.0`, from the PaperMC Maven repository.
  - License: MIT. Copyright 2018 Velocity Contributors. Full text: [licenses/velocity-api-LICENSE](licenses/velocity-api-LICENSE), copied from [`api/LICENSE` in PaperMC/Velocity](https://github.com/PaperMC/Velocity/blob/HEAD/api/LICENSE).
  - The published 3.4.0 POM and jar carry no license text, and the upstream `api/LICENSE` was not reachable at the 3.4.0 tag, so the MIT grant above comes from the repository's current `api/LICENSE`. Re-check it at the tag when it is accessible.
  - The Velocity proxy itself is GPLv3 ([PaperMC/Velocity](https://github.com/PaperMC/Velocity)). The plugin links only the API module and does not include proxy code.
  - The [offline lobby test](plugins/velocity/OFFLINE.md) runs a separately supplied [Velocity 3.4.0 build 566](https://fill.papermc.io/v3/projects/velocity/versions/3.4.0/builds/566) process (GPLv3, Velocity Contributors). No proxy binary is bundled.

- The optional isolated wake test uses [Paper 1.21.4 build 232](https://fill.papermc.io/v3/projects/paper/versions/1.21.4/builds/232) from PaperMC and its contributors ([GPLv3 and upstream notices](https://github.com/PaperMC/Paper/blob/12d8fe0beb21c1a1d9b093fb411884367cce9e7e/LICENSE.md)) with the Mojang Minecraft Java Edition 1.21.4 server ([Minecraft EULA](https://www.minecraft.net/eula)). They run as separate test processes. Neither server nor any world is bundled.

### Libraries the Velocity API brings onto the compile classpath

`velocity-api` 3.4.0 depends on these libraries. The plugin compiles against them, and the Velocity proxy supplies them at runtime; the plugin jar bundles none of them. The versions are the ones Gradle resolves for the plugin's build. Each license was read from the artifact's published POM (or its parent POM) in November 2026, except where noted.

- **Adventure 4.26.1** (`net.kyori:adventure-api`, `adventure-bom`, `adventure-key`, `adventure-text-logger-slf4j`, `adventure-text-minimessage`, and the `adventure-text-serializer-` modules `ansi`, `commons`, `gson`, `json`, `legacy` and `plain`): MIT, by the Adventure contributors ([PaperMC/adventure](https://github.com/PaperMC/adventure)).
- **aopalliance 1.0** (`aopalliance:aopalliance`, through Guice): Public Domain, per its POM ([aopalliance.sourceforge.net](http://aopalliance.sourceforge.net)).
- **ansi 1.1.1**, **examination 1.3.0** (`examination-api`, `examination-string`) and **option 1.1.0** (`net.kyori`): MIT, by KyoriPowered ([KyoriPowered/ansi](https://github.com/KyoriPowered/ansi), [KyoriPowered/examination](https://github.com/KyoriPowered/examination), [option.kyori.net](https://option.kyori.net)).
- **Brigadier, Velocity fork** (`com.velocitypowered:velocity-brigadier:1.0.0-SNAPSHOT`): MIT, Copyright (c) Microsoft Corporation, per the `LICENSE` at the head of [PaperMC/Brigadier](https://github.com/PaperMC/Brigadier/blob/master/LICENSE), a fork of [Mojang/brigadier](https://github.com/Mojang/brigadier). The published snapshot's POM and jar carry no license and name no commit, so this could not be confirmed for the exact artifact.
- **Caffeine 3.1.8** (`com.github.ben-manes.caffeine:caffeine`): Apache-2.0, by Ben Manes ([ben-manes/caffeine](https://github.com/ben-manes/caffeine)).
- **Checker Framework qualifiers 3.42.0** (`org.checkerframework:checker-qual`): MIT, by the Checker Framework developers ([checkerframework.org](https://checkerframework.org/)).
- **Configurate 4.1.2** (`org.spongepowered:configurate-core`, `configurate-gson`, `configurate-hocon`, `configurate-yaml`): Apache-2.0, by SpongePowered ([SpongePowered/Configurate](https://github.com/SpongePowered/Configurate)).
- **Error Prone annotations 2.21.1** (`com.google.errorprone:error_prone_annotations`): Apache-2.0, by Google LLC ([errorprone.info](https://errorprone.info)).
- **GeAnTyRef 1.3.11** (`io.leangen.geantyref:geantyref`): Apache-2.0, by Bojan Tomic ([leangen/geantyref](https://github.com/leangen/geantyref)).
- **Guava 31.0.1-jre** (`com.google.guava:guava`, with `failureaccess` 1.0.1 and the empty `listenablefuture` 9999.0 marker): Apache-2.0, by Google ([google/guava](https://github.com/google/guava)).
- **J2ObjC annotations 1.3** (`com.google.j2objc:j2objc-annotations`): Apache-2.0, by Google ([google/j2objc/](github.com/google/j2objc/)).
- **Jakarta Dependency Injection 2.0.1** (`jakarta.inject:jakarta.inject-api`) and **javax.inject 1** (`javax.inject:javax.inject`, through Guice): Apache-2.0 ([eclipse-ee4j/injection-api](https://github.com/eclipse-ee4j/injection-api); [atinject](http://code.google.com/p/atinject/)).
- **JSR 305 annotations 3.0.2** (`com.google.code.findbugs:jsr305`): Apache-2.0, per its parent POM ([findbugs.sourceforge.net](http://findbugs.sourceforge.net/)).
- **SnakeYAML 1.33** (`org.yaml:snakeyaml`, through Configurate): Apache-2.0, by Andrey Somov and contributors ([snakeyaml](https://bitbucket.org/snakeyaml/snakeyaml)).
- **Typesafe Config 1.4.1** (`com.typesafe:config`, through Configurate): Apache-2.0, by Lightbend ([lightbend/config](https://github.com/lightbend/config)).

Distributors of a Velocity proxy bundle follow Velocity's own license terms.

## GitHub Actions Workflow Files

The workflow files in [.github/workflows/](.github/workflows/) are project-owned and use AGPL-3.0-only, matching the project license:

- `.github/workflows/conformance-rs.yml`: Conformance testing with Rust
- `.github/workflows/go-validation.yml`: Go build and test validation
- `.github/workflows/protocol-validation.yml`: Protocol conformance checking
- `.github/workflows/supervised-pilot.yml`: Supervised pilot workflow
- `.github/workflows/velocity-plugin.yml`: Velocity plugin compilation and testing

## Notes on Dependency Distribution

1. **Test-only dependencies**: Dependencies that appear only in `go.sum` (not `go.mod`) are for testing purposes and are not included in distributions unless vendored.

2. **Rust conformance tool**: The `conformance-rs` Rust binary and its crates are an optional CI tool, not shipped with the main controller binary. They use their own Cargo.lock and license documentation.

3. **Gradle Velocity plugin**: The plugin JAR declares compile-only dependencies; runtime libraries come from the running Velocity proxy. The plugin does not bundle these third-party libraries.

4. **Distributing binaries**: When distributing Go-built binaries:
   - Include this THIRD_PARTY_NOTICES.md file
   - Include LICENSE and NOTICE files from the licenses/ directory as referenced
   - Reproduce Go runtime copyright notice in documentation per BSD license terms

## Last Updated

November 23, 2026
