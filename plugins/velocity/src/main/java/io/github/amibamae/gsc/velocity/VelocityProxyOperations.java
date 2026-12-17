package io.github.amibamae.gsc.velocity;

import com.velocitypowered.api.proxy.Player;
import com.velocitypowered.api.proxy.ProxyServer;
import com.velocitypowered.api.proxy.server.RegisteredServer;
import com.velocitypowered.api.proxy.server.ServerInfo;
import java.time.Duration;
import java.util.Map;
import java.util.Optional;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;

/** {@link ProxyOperations} backed by the Velocity API. */
final class VelocityProxyOperations implements ProxyOperations {
  private final ProxyServer proxy;
  private final Map<String, ServerInfo> registered = new ConcurrentHashMap<>();

  VelocityProxyOperations(ProxyServer proxy) {
    this.proxy = proxy;
  }

  @Override
  public synchronized void applyRegistration(String backendId, BackendAddress address) {
    ServerInfo info = new ServerInfo(backendId, address.toUnresolved());
    ServerInfo previous = registered.get(backendId);
    if (info.equals(previous)) {
      return;
    }
    if (previous != null) {
      // Connected players keep their existing connection; new connections
      // use the new address.
      proxy.unregisterServer(previous);
    }
    proxy.registerServer(info);
    registered.put(backendId, info);
  }

  @Override
  public synchronized void removeRegistration(String backendId) {
    ServerInfo previous = registered.remove(backendId);
    if (previous != null) {
      proxy.unregisterServer(previous);
    }
  }

  @Override
  public boolean probe(String backendId, BackendAddress address, Duration timeout) {
    Optional<RegisteredServer> server = proxy.getServer(backendId);
    if (server.isEmpty() || !server.get().getServerInfo().getAddress().equals(address.toUnresolved())) {
      return false;
    }
    try {
      server.get().ping().get(timeout.toMillis(), TimeUnit.MILLISECONDS);
      return true;
    } catch (InterruptedException e) {
      Thread.currentThread().interrupt();
      return false;
    } catch (ExecutionException | TimeoutException e) {
      return false;
    }
  }

  @Override
  public int connectedPlayers(String backendId) {
    return proxy.getServer(backendId).map(server -> server.getPlayersConnected().size()).orElse(0);
  }

  @Override
  public CompletableFuture<TransferResult> beginTransfer(Player player, String destinationBackendId, String sourceBackendId) {
    Optional<RegisteredServer> destination = proxy.getServer(destinationBackendId);
    if (!player.isActive()) {
      return CompletableFuture.completedFuture(TransferResult.NOT_CONNECTED);
    }
    if (sourceBackendId != null && !onBackend(player, sourceBackendId)) {
      return CompletableFuture.completedFuture(TransferResult.NOT_ON_SOURCE);
    }
    if (destination.isEmpty()) {
      return CompletableFuture.completedFuture(TransferResult.FAILED);
    }
    // The request belongs to this connection even if the account reconnects.
    return player.createConnectionRequest(destination.get()).connect()
        .thenApply(result -> result.isSuccessful() ? TransferResult.TRANSFERRED : TransferResult.FAILED);
  }

  private static boolean onBackend(Player player, String sourceBackendId) {
    return player.getCurrentServer()
        .map(connection -> connection.getServerInfo().getName())
        .filter(sourceBackendId::equals)
        .isPresent();
  }

  @Override
  public String proxyVersion() {
    return proxy.getVersion().getVersion();
  }
}
