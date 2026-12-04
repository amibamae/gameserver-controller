# ADR 0007: Player Opt-In for Unredacted Minecraft Logs

- **Status:** Accepted, deferred until after stable Protocol 1.0.0 and the reference lifecycle
- **Date:** 2026-12-04
- **Decision owners:** Project maintainers
- **Scope:** Forwarding Minecraft (Velocity and Paper) log text that can identify players to the optional VictoriaLogs integration. Other games are out of scope.
- **Related:** [Observability](../OBSERVABILITY.md), [privacy filter library](../CONFIGURATION.md#privacy-filter-library), [CONTRIBUTING telemetry rules](../../CONTRIBUTING.md)

## Context

The VictoriaLogs shipper supports only the `lifecycle` and `disabled` policies. `lifecycle` forwards categorical signals, never raw text, because per-player consent cannot currently be proven. The project rules require separate informed consent from the server owner and from each affected player before player-identifying data leaves the system, and require consent to be enforced centrally so no plugin or adapter can bypass it.

Raw Paper and Velocity logs would help diagnose problems, but they hold player names, IP addresses, UUIDs and chat. `internal/privacy` can redact IP addresses and UUIDs and keep known server values visible (`privacy.NewFilter`), but it does not detect names or free text.

## Decision

When this is built, players opt in to having their own data forwarded unredacted:

1. **The player chooses in game.** The Velocity plugin offers an opt-in command with a status and withdraw option. Before accepting, the player sees what is forwarded, where it goes and how long it is kept.
2. **The controller is the consent authority.** The plugin reports the choice; the controller stores it with a timestamp and the consent text version, and every forwarding path checks the controller's record. The plugin never decides on its own.
3. **The server owner also opts in.** Forwarding player data needs a third shipper policy alongside `lifecycle` and `disabled`, off by default.
4. **Everyone else stays redacted.** Log text passes through `privacy.NewFilter` with the server values and the consenting players' identifiers kept; all other player identifiers are redacted.
5. **Fail closed.** If consent state is missing, stale or cannot be verified, every player is treated as not consenting.
6. **Withdrawal stops forwarding** for that player promptly.
7. **Chat is never forwarded**, even with consent. Chat can name or quote other players, so one player's consent cannot cover it.
8. **Minecraft only.** This applies to the Velocity/Paper reference stack. For any future game, the maintainers decide separately whether it needs the same mechanism or none.

## Open questions for implementation

- How to redact the names of non-consenting players, since the filter does not detect names.
- How consent state reaches the game-server VMs where Paper logs are read, or whether those logs go through the controller instead.
- Whether VictoriaLogs can delete one player's records after withdrawal; if not, what retention limit applies.
- The wording of the consent text, and any legal requirements such as rules for minors.
- The protocol schemas for the consent record and the plugin-to-controller report, added protocol-first.

## Consequences

- Nothing changes now. The shipper stays `lifecycle` or `disabled`, and notifications stay free of player data by construction.
- This is not a Protocol 1.0.0 gate and does not authorize implementation before the reference lifecycle and stable protocol are complete.
- The design stays deliberately small: no chat, no cross-game framework, and no new logging service.
