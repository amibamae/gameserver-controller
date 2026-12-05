# ADR 0007: Player Opt-In for Unredacted Minecraft Logs

- **Status:** Accepted, deferred until after stable Protocol 1.0.0 and the reference lifecycle
- **Date:** 2026-12-04
- **Decision owners:** Project maintainers
- **Scope:** Forwarding Minecraft (Velocity and Paper) log text that can identify players to optional VictoriaLogs, and privacy boundaries for future chat relays and external control panels. Other games are out of scope.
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
7. **Chat is never forwarded through log shipping**, even with consent. Chat can name or quote other players, so one player's consent cannot cover it. A future public-chat relay is a separate feature with the limits below.
8. **Minecraft only.** This applies to the Velocity/Paper reference stack. For any future game, the maintainers decide separately whether it needs the same mechanism or none.

### Chat visibility

- **Private by default, per server.** General chat stays in game and is excluded from GSC exports and relays. Do not infer visibility from whitelist settings or public reachability. “Private” does not promise that trusted operators cannot read the server's local console or logs.
- **Public chat is a separate, deferred opt-in.** If implemented, an operator explicitly enables a named destination for structured general-chat events. Before players chat, tell them where messages will appear, whether the destination is publicly readable or archived, and what is retained. Apply the existing consent rules to identifying data; a public server or an owner opt-in is not player consent.
- **Never relay whispers, staff chat, commands, or unclassified messages.** Do not scrape console output or log files to build a relay. The public-chat setting does not change log-shipping policy, disable redaction, or authorize sharing other player data.

### External consoles and control panels

- An external panel such as Pterodactyl is a separate trust boundary. Restrict the raw console and other raw access paths (game log files, SFTP, and exports or backups containing logs) to trusted operators. In Pterodactyl, `control.console` gates command input, not console visibility; the upstream Panel grants subusers WebSocket access by default and Wings sends console output over it. Verify the deployed version and effective permissions before granting access. See [Panel subuser permissions](https://github.com/pterodactyl/panel/blob/1.0-develop/app/Http/Controllers/Api/Client/Servers/SubuserController.php), [console command permission](https://github.com/pterodactyl/panel/blob/1.0-develop/resources/scripts/components/server/console/Console.tsx), and [Wings console events](https://github.com/pterodactyl/wings/blob/develop/router/websocket/listeners.go).
- Keep any initial integration to lifecycle controls and structured status. Do not mirror the raw console into GSC, VictoriaLogs, Discord, or a public status view. Give helpers who should not see chat a separate status view rather than a panel account with raw access.
- GSC cannot redact text already written to an independently accessible console or file. If a deployment must keep chat out of raw operator views too, suppress it at the game source. Before enabling an integration, use synthetic chat to check the effective low-privilege console, file and export paths; do not expose raw access when isolation cannot be verified.

## Open questions for implementation

- How to redact the names of non-consenting players, since the filter does not detect names.
- How consent state reaches the game-server VMs where Paper logs are read, or whether those logs go through the controller instead.
- Whether VictoriaLogs can delete one player's records after withdrawal; if not, what retention limit applies.
- The wording of the consent text, and any legal requirements such as rules for minors.
- The protocol schemas for the consent record and the plugin-to-controller report, added protocol-first.

## Consequences

- Nothing changes now. The shipper stays `lifecycle` or `disabled`, and notifications stay free of player data by construction.
- This is not a Protocol 1.0.0 gate and does not authorize implementation before the reference lifecycle and stable protocol are complete.
- The design stays deliberately small: no chat in log exports, no panel or relay implementation in this decision, no cross-game framework, and no new logging service.
