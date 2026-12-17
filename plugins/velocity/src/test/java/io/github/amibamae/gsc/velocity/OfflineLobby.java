package io.github.amibamae.gsc.velocity;

import com.google.inject.Inject;
import com.velocitypowered.api.event.Subscribe;
import com.velocitypowered.api.event.command.CommandExecuteEvent;
import com.velocitypowered.api.event.connection.DisconnectEvent;
import com.velocitypowered.api.event.connection.PostLoginEvent;
import com.velocitypowered.api.event.player.ServerPostConnectEvent;
import com.velocitypowered.api.event.player.ServerPreConnectEvent;
import com.velocitypowered.api.proxy.Player;
import com.velocitypowered.api.proxy.ProxyServer;
import java.io.IOException;
import java.time.Clock;
import java.time.Duration;
import java.util.HashSet;
import java.util.IdentityHashMap;
import java.util.Map;
import java.util.Set;
import net.kyori.adventure.text.Component;

/** Test plugin only. The Go harness supplies one staging world and a scripted loopback backend. */
public final class OfflineLobby {
  private static final String WORLD = "survival";
  private static final String LOBBY = "lobby";
  private final SessionRegistry sessions = new SessionRegistry(Clock.systemUTC());
  private final Map<Player, String> connections = new IdentityHashMap<>();
  private final Set<String> waiting = new HashSet<>();
  private final Set<String> cleared = new HashSet<>();
  private final ProxyServer proxy;
  private final VelocityProxyOperations operations;
  private final ProvisionClient client = new ProvisionClient();
  private final boolean alias = Boolean.parseBoolean(System.getenv("GSC_TEST_ALIAS"));
  private boolean pending;

  @Inject
  public OfflineLobby(ProxyServer proxy) {
    this.proxy = proxy;
    operations = new VelocityProxyOperations(proxy);
  }

  @Subscribe
  public synchronized void login(PostLoginEvent event) {
    Player player = event.getPlayer();
    connections.put(player, sessions.connect(player));
  }

  @Subscribe
  public synchronized void disconnect(DisconnectEvent event) {
    Player player = event.getPlayer();
    String session = connections.remove(player);
    waiting.remove(session);
    cleared.remove(session);
    sessions.disconnect(player);
  }

  // Registration for a probe must never expose an unchecked native /server route.
  @Subscribe
  public synchronized void checkTransfer(ServerPreConnectEvent event) {
    if (WORLD.equals(event.getOriginalServer().getServerInfo().getName())
        && !cleared.remove(connections.get(event.getPlayer()))) {
      event.setResult(ServerPreConnectEvent.ServerResult.denied());
    }
  }

  @Subscribe
  public synchronized void connected(ServerPostConnectEvent event) {
    Player player = event.getPlayer();
    String backend = player.getCurrentServer().orElseThrow().getServerInfo().getName();
    sessions.connectedTo(player, backend, LOBBY);
    if (!LOBBY.equals(backend)) {
      waiting.remove(connections.get(player));
    } else if (event.getPreviousServer() == null && player.getVirtualHost()
        .filter(host -> "survival.test".equalsIgnoreCase(host.getHostString())).isPresent()) {
      join(player);
    }
    player.sendMessage(Component.text("gsc-connected-" + backend));
  }

  @Subscribe
  public synchronized void command(CommandExecuteEvent event) {
    String command = event.getCommand();
    if (!(event.getCommandSource() instanceof Player player)) {
      return;
    }
    if (command.equalsIgnoreCase("gsc server survival") || (alias && command.equalsIgnoreCase("server survival"))) {
      event.setResult(CommandExecuteEvent.CommandResult.denied());
      join(player);
    }
  }

  private void join(Player player) {
    String session = connections.get(player);
    if (session == null || player.getCurrentServer().map(s -> s.getServerInfo().getName())
        .filter(LOBBY::equals).isEmpty()) {
      return;
    }
    sessions.setCohort(player, WORLD);
    waiting.add(session);
    player.sendMessage(Component.text("gsc-waiting"));
    if (!pending) {
      pending = true;
      proxy.getScheduler().buildTask(this, this::provision).schedule();
    }
  }

  private void provision() {
    String confirmed = null;
    try {
      String id = client.provision();
      BackendAddress target = new BackendAddress("127.0.0.1", Integer.parseInt(System.getenv("GSC_TEST_BACKEND")));
      operations.applyRegistration(WORLD, target);
      if (operations.probe(WORLD, target, Duration.ofSeconds(3))) {
        confirmed = id;
      }
    } catch (InterruptedException interrupted) {
      Thread.currentThread().interrupt();
    } catch (IOException | RuntimeException refused) {
      // Fail closed. Never expose a management response or credential to a player.
    } finally {
      finish(confirmed);
    }
  }

  private synchronized void finish(String confirmed) {
    pending = false;
    for (String session : waiting) {
      if (confirmed == null) {
        sessions.connectedPlayer(session).ifPresent(player -> {
          sessions.setCohort(player, null);
          player.sendMessage(Component.text("gsc-refused"));
        });
      } else {
        sessions.beginWaitingTransfer(session, LOBBY, WORLD, player -> {
          cleared.add(session);
          player.sendMessage(Component.text("gsc-confirmed-" + confirmed));
          return operations.beginTransfer(player, WORLD, LOBBY);
        });
      }
    }
    waiting.clear();
  }
}
