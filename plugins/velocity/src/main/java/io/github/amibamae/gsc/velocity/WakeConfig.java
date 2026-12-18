package io.github.amibamae.gsc.velocity;

import com.moandjiezana.toml.Toml;
import com.velocitypowered.api.proxy.Player;
import java.nio.file.Path;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.UUID;

/** One operator-selected staging target. No destinations or request fields come from players. */
record WakeConfig(String world, String hostname, String serverId, String backupId,
    int controllerPort, BackendAddress backend, Path tokenFile, Path requestFile,
    Set<UUID> players, boolean offlineClients, boolean alias) {

  static WakeConfig parse(Toml root) {
    Toml wake = root.getTable("wake");
    if (wake == null || !wake.getBoolean("enabled", false)) {
      return null;
    }
    String world = id(wake, "world");
    require(BackendRegistry.validId(world), "invalid wake backend name");
    String host = wake.getString("hostname", "");
    require(host.isEmpty() || (host.length() <= 253 && host.matches("[A-Za-z0-9-]+(\\.[A-Za-z0-9-]+)*")),
        "invalid wake hostname");
    return new WakeConfig(world, host, id(wake, "server-id"), id(wake, "backup-id"),
        port(wake, "controller-port"), new BackendAddress("127.0.0.1", port(wake, "backend-port")),
        file(wake, "token-file"), file(wake, "request-file"), allowed(wake),
        wake.getBoolean("allow-offline-test-clients", false), wake.getBoolean("server-alias", false));
  }

  void validate(BridgeConfig config, Set<String> servers, boolean localProxy) {
    require(localProxy && config.bind().isLoopbackAddress(), "staging wake requires loopback listeners");
    require(servers.contains(config.fallback()), "wake requires a static fallback");
    require(servers.stream().noneMatch(world::equalsIgnoreCase)
        && config.joinBackends().isEmpty() && config.forcedHosts().isEmpty(),
        "wake requires a dedicated route outside static and managed join routes");
  }

  boolean allows(Player player) {
    return (player.isOnlineMode() || offlineClients) && player.getRemoteAddress().getAddress().isLoopbackAddress()
        && players.contains(player.getUniqueId());
  }

  private static String id(Toml wake, String key) {
    String value = wake.getString(key, "");
    require(value.matches("[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}"), "invalid wake." + key);
    return value;
  }

  private static int port(Toml wake, String key) {
    long port = wake.getLong(key, 0L);
    require(port > 0 && port <= 65535, "invalid wake." + key);
    return (int) port;
  }

  private static Path file(Toml wake, String key) {
    Path path = Path.of(wake.getString(key, ""));
    require(path.isAbsolute(), "absolute path required for wake." + key);
    return path;
  }

  private static Set<UUID> allowed(Toml wake) {
    List<String> ids = wake.getList("allowed-players", List.of());
    require(!ids.isEmpty(), "wake requires an explicit player allowlist");
    Set<UUID> allowed = new HashSet<>();
    for (String id : ids) {
      require(id.matches("[a-fA-F0-9-]{36}"), "invalid wake player UUID");
      allowed.add(UUID.fromString(id));
    }
    return Set.copyOf(allowed);
  }

  private static void require(boolean condition, String message) {
    if (!condition) {
      throw new IllegalArgumentException(message);
    }
  }
}
