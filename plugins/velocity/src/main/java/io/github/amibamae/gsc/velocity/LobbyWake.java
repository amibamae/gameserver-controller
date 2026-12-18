package io.github.amibamae.gsc.velocity;

import com.velocitypowered.api.event.Subscribe;
import com.velocitypowered.api.event.command.CommandExecuteEvent;
import com.velocitypowered.api.event.connection.DisconnectEvent;
import com.velocitypowered.api.event.player.ServerPostConnectEvent;
import com.velocitypowered.api.event.player.ServerPreConnectEvent;
import com.velocitypowered.api.proxy.Player;
import com.velocitypowered.api.proxy.ProxyServer;
import java.io.IOException;
import java.time.Duration;
import java.util.HashMap;
import java.util.HashSet;
import java.util.IdentityHashMap;
import java.util.Map;
import java.util.Set;
import net.kyori.adventure.text.Component;

/** Single-flight lobby wake. Only an original connection can consume its transfer permit. */
public final class LobbyWake {
  private final SessionRegistry sessions;
  private final Map<Player, String> connections = new IdentityHashMap<>();
  private final Set<String> waiting = new HashSet<>();
  private final Map<String, WakeDestination.Permit> cleared = new HashMap<>();
  private final ProxyServer proxy;
  private final VelocityProxyOperations operations;
  private final ProvisionClient client;
  private final WakeDestination destination;
  private final GscBridgePlugin owner;
  private final WakeConfig config;
  private final String lobby;
  private boolean pending;
  private boolean closed;

  LobbyWake(GscBridgePlugin owner, ProxyServer proxy, SessionRegistry sessions,
      VelocityProxyOperations operations, String lobby, WakeConfig config, ProvisionClient client) {
    this.owner = owner;
    this.proxy = proxy;
    this.sessions = sessions;
    this.operations = operations;
    this.lobby = lobby;
    this.config = config;
    destination = new WakeDestination(config.world(), config.backend());
    this.client = client;
  }

  WakeDestination destination() {
    return destination;
  }

  synchronized void login(Player player, String session) {
    connections.put(player, session);
  }

  synchronized void close() {
    closed = true;
    waiting.clear();
    cleared.clear();
    connections.clear();
    destination.clear();
    operations.removeRegistration(config.world());
  }

  @Subscribe
  public synchronized void disconnect(DisconnectEvent event) {
    String session = connections.remove(event.getPlayer());
    waiting.remove(session);
    cleared.remove(session);
  }

  // The probe registration must never open an unchecked native /server route.
  @Subscribe(priority = -100)
  public synchronized void checkTransfer(ServerPreConnectEvent event) {
    var server = event.getResult().getServer();
    if (server.isEmpty()) {
      return;
    }
    var info = server.get().getServerInfo();
    if (!config.world().equalsIgnoreCase(info.getName())) {
      withdraw(event.getPlayer());
      return;
    }
    Player player = event.getPlayer();
    String session = connections.get(player);
    WakeDestination.Permit permit = cleared.remove(session);
    if (closed || !destination.current(permit) || !config.allows(player)
        || !info.getAddress().equals(permit.backend().address().toUnresolved())
        || sessions.connectedPlayer(session).orElse(null) != player || !inLobby(player)) {
      event.setResult(ServerPreConnectEvent.ServerResult.denied());
    }
  }

  boolean matchesHost(Player player) {
    return !config.hostname().isEmpty() && player.getVirtualHost()
        .map(host -> host.getHostString().replaceFirst("\\.$", ""))
        .filter(config.hostname()::equalsIgnoreCase).isPresent();
  }

  @Subscribe
  public synchronized void connected(ServerPostConnectEvent event) {
    Player player = event.getPlayer();
    if (!inLobby(player)) {
      withdraw(player);
    } else if (event.getPreviousServer() == null && matchesHost(player)) {
      join(player);
    }
  }

  @Subscribe(priority = -100)
  public synchronized void command(CommandExecuteEvent event) {
    if (!(event.getCommandSource() instanceof Player player) || !unhandled(event.getResult())) {
      return;
    }
    String command = event.getCommand().strip();
    boolean own = !proxy.getCommandManager().hasCommand("gsc");
    if (own && inLobby(player) && cancels(command)) {
      event.setResult(CommandExecuteEvent.CommandResult.denied());
      withdraw(player);
      player.sendMessage(Component.text("No longer waiting for " + config.world() + "."));
      return;
    }
    boolean alias = config.alias() && command.equalsIgnoreCase("server " + config.world())
        && nativeServerCommand(player);
    if (alias || (own && command.equalsIgnoreCase("gsc server " + config.world()))) {
      event.setResult(CommandExecuteEvent.CommandResult.denied());
      join(player);
    }
  }

  private static boolean unhandled(CommandExecuteEvent.CommandResult result) {
    return result.isAllowed() && !result.isForwardToServer() && result.getCommand().isEmpty();
  }

  private boolean cancels(String command) {
    return command.equalsIgnoreCase("gsc cancel") || command.equalsIgnoreCase("gsc server " + lobby);
  }

  private boolean nativeServerCommand(Player player) {
    var manager = proxy.getCommandManager();
    var meta = manager.getCommandMeta("server");
    return meta != null && meta.getPlugin() != null && manager.hasCommand("server", player)
        && proxy.getPluginManager().fromInstance(meta.getPlugin())
            .map(plugin -> "velocity".equals(plugin.getDescription().getId())).orElse(false);
  }

  private boolean inLobby(Player player) {
    return player.getCurrentServer().map(s -> s.getServerInfo().getName()).filter(lobby::equals).isPresent();
  }

  private void withdraw(Player player) {
    String session = connections.get(player);
    boolean requested = waiting.remove(session);
    if (cleared.remove(session) != null || requested) {
      sessions.setCohort(player, null);
    }
  }

  private void join(Player player) {
    String session = connections.get(player);
    if (closed || session == null || !inLobby(player) || !config.allows(player)
        || sessions.connectedPlayer(session).orElse(null) != player) {
      player.sendMessage(Component.text("Wake unavailable."));
      return;
    }
    if (cleared.containsKey(session)) {
      return;
    }
    sessions.setCohort(player, config.world());
    waiting.add(session);
    player.sendMessage(Component.text("Waiting for " + config.world() + "."));
    if (!pending) {
      pending = true;
      proxy.getScheduler().buildTask(owner, this::provision).schedule();
    }
  }

  private synchronized boolean register(WakeDestination.Permit permit) {
    if (closed || waiting.isEmpty() || !destination.current(permit)) {
      return false;
    }
    operations.applyRegistration(config.world(), permit.backend().address());
    return true;
  }

  private void provision() {
    WakeDestination.Permit confirmed = null;
    try {
      var ready = client.provision(destination);
      var permit = destination.await(ready);
      if (register(permit) && operations.probe(config.world(), permit.backend().address(), Duration.ofSeconds(3))) {
        client.recheck(ready);
        confirmed = permit;
      }
    } catch (InterruptedException interrupted) {
      Thread.currentThread().interrupt();
    } catch (IOException | RuntimeException refused) {
      // Fail closed. Never expose a management response or credential to a player.
    } finally {
      finish(confirmed);
    }
  }

  private synchronized void finish(WakeDestination.Permit confirmed) {
    pending = false;
    if (!destination.current(confirmed)) {
      destination.clear();
      operations.removeRegistration(config.world());
    }
    Set<String> batch = Set.copyOf(waiting);
    waiting.clear();
    for (String session : batch) {
      if (!destination.current(confirmed)) {
        sessions.connectedPlayer(session).ifPresent(player -> {
          sessions.setCohort(player, null);
          player.sendMessage(Component.text("Could not verify " + config.world() + "."));
        });
      } else {
        sessions.beginWaitingTransfer(session, lobby, config.world(), player -> {
          cleared.put(session, confirmed);
          player.sendMessage(Component.text("Connecting to " + config.world() + "."));
          var result = operations.beginTransfer(player, config.world(), lobby);
          result.whenComplete((outcome, error) -> transferEnded(session, confirmed));
          return result;
        });
      }
    }
  }

  private synchronized void transferEnded(String session, WakeDestination.Permit ready) {
    cleared.remove(session, ready);
  }
}
