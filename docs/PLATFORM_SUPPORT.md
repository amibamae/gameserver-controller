# Platform support

Linux AMD64 and ARM64 are GSC's primary supported build targets. The Linux
reference deployment and existing release gates remain unchanged. Read the
[roadmap](ROADMAP.md) for live deployment and recovery verification; a passing
build is not a production deployment claim.

| Target | GitHub CI scope | Support boundary |
| --- | --- | --- |
| Linux AMD64, ARM64 | Native full Go suite, lifecycle and recovery tests | Primary build targets; the reference installer and execution stack target Debian/systemd. |
| Windows AMD64, ARM64 | Native build, adapter validation, scripted restart recovery, and management package tests | Portability smoke coverage; the full suite and native service installation are not qualified. |
| macOS AMD64, ARM64 | Native controller and CLI builds, portable configuration tests | Development/CLI target. This does not qualify a production controller, native service installation, or notarized releases. |
| FreeBSD AMD64, ARM64 | Cross-builds from Linux | Compile coverage only. Native tests would require isolated FreeBSD guests. No FreeBSD service integration is provided. |

Windows, macOS, and FreeBSD are advisory checks, not new Linux release gates.
Keep protocol contracts and durable operation rules independent of the host.
Put OS-specific permissions, durable file operations and service control behind
platform implementations. Do not bypass these safeguards to make a build pass.
