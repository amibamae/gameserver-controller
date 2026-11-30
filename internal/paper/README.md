# Paper Minecraft Game Adapter

The Paper game adapter implements the controller's game contract for Minecraft servers running on the Paper fork.

## Capabilities

This adapter supports all game capabilities defined in the protocol:

- `game.release.describe` - Describe Paper releases and requirements
- `game.install` - Install a pinned Paper release
- `game.configure` - Apply validated configuration
- `game.validate_installation` - Verify installation artifacts
- `game.readiness.check` - Perform Paper-specific readiness checks
- `game.health.check` - Check ongoing server health
- `game.save.request` - Request game-native save/flush (Paper's autosave support)
- `game.data.describe` - Describe persistent world data paths
- `game.backup.prepare` - Prepare world for consistent backup
- `game.backup.capture` - Capture world data via bounded stream transfer
- `game.backup.validate` - Validate backup manifest and content
- `game.compatibility.check` - Check backup compatibility with target release
- `game.restore` - Restore verified backup to exact target
- `game.restore.inspect` - Inspect restore execution for reconciliation
- `game.migrate` - Perform explicitly supported migration

## Implementation Status

**Phase:** Initial implementation (fake adapter tests first, then real Vultr integration)

The adapter follows the same pattern as other game adapters and integrates with:
- Wasabi storage for world data backup/restore
- Paper-specific commands and artifacts
- Controller's durable workflow engine
