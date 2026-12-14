package io.github.amibamae.gsc.velocity;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;

import com.velocitypowered.api.proxy.Player;
import java.lang.reflect.Proxy;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.time.Instant;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.CompletableFuture;
import org.junit.jupiter.api.Test;
import org.slf4j.Logger;

/**
 * Requirement L121: transfer messages and logs expose no player names, UUIDs,
 * IP addresses or chat. The Go adapter side is tested against the published
 * vector; this checks the plugin's own logger. The proxy fails a transfer
 * with an exception whose message and cause carry the vector's four privacy
 * canaries, and neither the plugin's log lines nor the bridge reply may
 * contain them.
 */
class PrivacyCanaryLogTest {
  static final String TOKEN = "test-token-0123456789abcdef";
  static final String INSTANCE =
      "{\"adapter_id\":\"hosting.example\",\"environment_id\":\"test\",\"resource_kind\":\"instance\",\"external_id\":\"instance-test-privacy-001\"}";
  // velocity-transfer-privacy-canaries.json input.privacy_probes
  static final List<String> CANARIES = List.of(
      "synthetic-account-name-canary",
      "synthetic-account-uuid-canary",
      "synthetic-ip-address-canary",
      "synthetic-chat-canary");

  /** Records every logger call with its arguments; reports every level enabled. */
  static Logger capturingLogger(List<String> lines) {
    return (Logger) Proxy.newProxyInstance(Logger.class.getClassLoader(), new Class<?>[] {Logger.class}, (proxy, method, args) -> {
      if (method.getReturnType() == boolean.class) {
        return true;
      }
      if (method.getReturnType() == String.class) {
        return "privacy-canary-test";
      }
      lines.add(method.getName() + " " + Arrays.deepToString(args));
      return null;
    });
  }

  /** A proxy whose transfer fails with player data in the exception. */
  static final class LeakyProxy implements ProxyOperations {
    BackendAddress registered;

    @Override
    public void applyRegistration(String backendId, BackendAddress address) {
      registered = address;
    }

    @Override
    public void removeRegistration(String backendId) {
      registered = null;
    }

    @Override
    public boolean probe(String backendId, BackendAddress address, Duration timeout) {
      return address.equals(registered);
    }

    @Override
    public int connectedPlayers(String backendId) {
      return 0;
    }

    @Override
    public CompletableFuture<TransferResult> beginTransfer(Player player, String destinationBackendId, String sourceBackendId) {
      throw new IllegalStateException("could not move " + String.join(" ", CANARIES),
          new RuntimeException("cause for " + String.join(" ", CANARIES)));
    }

    @Override
    public String proxyVersion() {
      return "3.4.0-test";
    }
  }

  @Test
  void transferFailureLogsNoPlayerData() throws Exception {
    MutableClock clock = new MutableClock(Instant.parse("2026-11-07T10:00:00Z"));
    BackendRegistry backends = new BackendRegistry(Set.of("lobby"), Duration.ofSeconds(15), clock);
    SessionRegistry sessions = new SessionRegistry(clock);
    BridgeService service = new BridgeService("velocity-edge-001", backends, sessions, new LeakyProxy(), clock, () -> {});
    List<String> lines = new ArrayList<>();
    BridgeHttpServer server = new BridgeHttpServer(service, TOKEN.getBytes(StandardCharsets.UTF_8), true, capturingLogger(lines));
    InetSocketAddress bound = server.start(new InetSocketAddress(InetAddress.getLoopbackAddress(), 0));
    try {
      URI base = URI.create("http://127.0.0.1:" + bound.getPort());
      HttpClient client = HttpClient.newBuilder().proxy(HttpClient.Builder.NO_PROXY).connectTimeout(Duration.ofSeconds(5)).build();
      HttpResponse<String> registered = send(client, base, "PUT", "/v1/backends/paper-main",
          "{\"instance_ref\":" + INSTANCE + ",\"address\":\"203.0.113.20:25565\"}");
      assertEquals(200, registered.statusCode(), registered.body());

      Player player = TestPlayer.connection(UUID.randomUUID());
      String session = sessions.connect(player);
      sessions.connectedTo(player, "lobby", "lobby");
      HttpResponse<String> transfer = send(client, base, "POST", "/v1/sessions/" + session + "/transfer",
          "{\"destination_backend_id\":\"paper-main\"}");

      assertEquals(500, transfer.statusCode(), transfer.body());
      assertEquals(List.of("warn [Bridge request failed with {}, IllegalStateException]"), lines);
      for (String canary : CANARIES) {
        assertFalse(transfer.body().contains(canary), "bridge reply leaks " + canary + ": " + transfer.body());
        for (String line : lines) {
          assertFalse(line.contains(canary), "plugin log leaks " + canary + ": " + line);
        }
      }
    } finally {
      server.stop();
    }
  }

  static HttpResponse<String> send(HttpClient client, URI base, String method, String path, String body) throws Exception {
    HttpRequest request = HttpRequest.newBuilder(base.resolve(path)).timeout(Duration.ofSeconds(5))
        .header("Authorization", "Bearer " + TOKEN)
        .method(method, HttpRequest.BodyPublishers.ofString(body))
        .build();
    return client.send(request, HttpResponse.BodyHandlers.ofString());
  }
}
