package io.github.amibamae.gsc.velocity;

import com.velocitypowered.api.proxy.Player;
import java.security.SecureRandom;
import java.time.Clock;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.HexFormat;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.UUID;
import java.util.concurrent.CompletableFuture;
import java.util.function.Function;

/**
 * Opaque, per-connection session IDs and waiting cohorts. Session IDs are
 * random and never derived from the player's account. The player's UUID stays
 * inside this class and the transfer path; it is never returned by the API.
 */
final class SessionRegistry {
  static final Duration DISCONNECTED_RETENTION = Duration.ofMinutes(10);

  /** What the API may reveal about one session. */
  record SessionView(String sessionId, boolean connected, String backendId, String cohortId, Instant observedAt) {}

  /** A connected member of a waiting cohort, for the automatic mover only. */
  record Waiting(String sessionId, String backendId, String cohortId, Instant waitingSince) {}

  private static final class Entry {
    final String sessionId;
    Player player;
    String backendId;
    String cohortId;
    Instant waitingSince;
    Instant disconnectedAt;

    Entry(String sessionId, Player player) {
      this.sessionId = sessionId;
      this.player = player;
    }
  }

  private final Clock clock;
  private final SecureRandom random = new SecureRandom();
  private final Map<String, Entry> bySession = new HashMap<>();
  private final Map<UUID, Entry> byPlayer = new HashMap<>();

  SessionRegistry(Clock clock) {
    this.clock = clock;
  }

  /** Starts a new session for a player who just connected to the proxy. */
  synchronized String connect(Player player) {
    purge();
    UUID account = player.getUniqueId();
    Entry previous = byPlayer.get(account);
    if (previous != null) {
      endSession(previous);
    }
    byte[] bytes = new byte[16];
    random.nextBytes(bytes);
    String id = HexFormat.of().formatHex(bytes);
    Entry entry = new Entry(id, player);
    bySession.put(id, entry);
    byPlayer.put(account, entry);
    return id;
  }

  /** Records the backend a player is now connected to. */
  synchronized void connectedTo(Player player, String backendId, String fallbackId) {
    Entry entry = activeEntry(player);
    if (entry == null) {
      return;
    }
    entry.backendId = backendId;
    if (!backendId.equals(fallbackId)) {
      // A player who reached a real backend is no longer waiting.
      entry.cohortId = null;
      entry.waitingSince = null;
    }
  }

  synchronized void setCohort(Player player, String cohortId) {
    Entry entry = activeEntry(player);
    if (entry != null) {
      if (cohortId == null || !cohortId.equals(entry.cohortId)) {
        entry.waitingSince = cohortId == null ? null : clock.instant();
      }
      entry.cohortId = cohortId;
    }
  }

  synchronized void disconnect(Player player) {
    Entry entry = activeEntry(player);
    if (entry != null) {
      byPlayer.remove(player.getUniqueId());
      endSession(entry);
    }
    purge();
  }

  // Events from a replaced connection must not update its successor.
  private Entry activeEntry(Player player) {
    Entry entry = byPlayer.get(player.getUniqueId());
    return entry != null && entry.player == player ? entry : null;
  }

  private void endSession(Entry entry) {
    entry.disconnectedAt = clock.instant();
    entry.player = null;
    entry.backendId = null;
    entry.cohortId = null;
    entry.waitingSince = null;
  }

  synchronized Optional<SessionView> view(String sessionId) {
    purge();
    Entry entry = bySession.get(sessionId);
    if (entry == null) {
      return Optional.empty();
    }
    boolean connected = entry.disconnectedAt == null;
    return Optional.of(new SessionView(entry.sessionId, connected, connected ? entry.backendId : null, connected ? entry.cohortId : null, clock.instant()));
  }

  /** Returns the exact live connection for a session, for the transfer path only. */
  synchronized Optional<Player> connectedPlayer(String sessionId) {
    Entry entry = bySession.get(sessionId);
    return entry == null ? Optional.empty() : Optional.ofNullable(entry.player);
  }

  synchronized Optional<CompletableFuture<ProxyOperations.TransferResult>> beginTransfer(
      String sessionId, Function<Player, CompletableFuture<ProxyOperations.TransferResult>> begin) {
    return connectedPlayer(sessionId).map(begin);
  }

  // Keep the connection and waiting intent stable through nonblocking dispatch.
  // Callers must wait for the future after releasing the session monitor.
  synchronized Optional<CompletableFuture<ProxyOperations.TransferResult>> beginWaitingTransfer(
      String sessionId, String fallbackId, String cohortId,
      Function<Player, CompletableFuture<ProxyOperations.TransferResult>> begin) {
    Entry entry = bySession.get(sessionId);
    if (entry == null || !fallbackId.equals(entry.backendId) || !cohortId.equals(entry.cohortId)) {
      return Optional.empty();
    }
    return beginTransfer(sessionId, begin);
  }

  synchronized List<String> cohort(String cohortId) {
    List<String> members = new ArrayList<>();
    for (Entry entry : byPlayer.values()) {
      if (entry.disconnectedAt == null && cohortId.equals(entry.cohortId)) {
        members.add(entry.sessionId);
      }
    }
    members.sort(null);
    return members;
  }

  /** Connected members of every waiting cohort. */
  synchronized List<Waiting> waiting() {
    List<Waiting> members = new ArrayList<>();
    for (Entry entry : byPlayer.values()) {
      if (entry.disconnectedAt == null && entry.cohortId != null) {
        members.add(new Waiting(entry.sessionId, entry.backendId, entry.cohortId, entry.waitingSince));
      }
    }
    return members;
  }

  private void purge() {
    Instant cutoff = clock.instant().minus(DISCONNECTED_RETENTION);
    bySession.values().removeIf(entry -> entry.disconnectedAt != null && entry.disconnectedAt.isBefore(cutoff));
  }
}
