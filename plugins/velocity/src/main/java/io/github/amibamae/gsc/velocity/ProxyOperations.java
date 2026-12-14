package io.github.amibamae.gsc.velocity;

import com.velocitypowered.api.proxy.Player;
import java.time.Duration;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.ExecutionException;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.TimeoutException;

/**
 * The proxy actions the bridge needs. The Velocity implementation is
 * {@link VelocityProxyOperations}; tests use a fake. Keeping this small also
 * makes the bridge easier to port to another proxy.
 */
interface ProxyOperations {
  /** Transfer results reported by the proxy. */
  enum TransferResult {
    TRANSFERRED,
    /** The selected connection closed before dispatch. */
    NOT_CONNECTED,
    /** The selected connection has left the backend required for an automatic move. */
    NOT_ON_SOURCE,
    /** The proxy tried and the player stayed where they were. */
    FAILED,
    /** The proxy did not answer in time; the player may or may not have moved. */
    UNKNOWN
  }

  /** Adds or replaces the proxy's server entry for a managed backend. */
  void applyRegistration(String backendId, BackendAddress address);

  /** Removes the proxy's server entry for a managed backend. */
  void removeRegistration(String backendId);

  /** Checks whether the backend answers at this address. */
  boolean probe(String backendId, BackendAddress address, Duration timeout);

  /** Number of players currently connected to the backend. */
  int connectedPlayers(String backendId);

  /** Starts a move of the selected connection without waiting for its result. */
  CompletableFuture<TransferResult> beginTransfer(Player player, String destinationBackendId, String sourceBackendId);

  static TransferResult awaitTransfer(CompletableFuture<TransferResult> pending, Duration timeout) {
    try {
      return pending.get(timeout.toMillis(), TimeUnit.MILLISECONDS);
    } catch (InterruptedException e) {
      Thread.currentThread().interrupt();
      return TransferResult.UNKNOWN;
    } catch (TimeoutException e) {
      return TransferResult.UNKNOWN;
    } catch (ExecutionException e) {
      return TransferResult.FAILED;
    }
  }

  String proxyVersion();
}
