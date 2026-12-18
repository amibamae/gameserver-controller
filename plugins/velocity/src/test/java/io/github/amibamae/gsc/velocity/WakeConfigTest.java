package io.github.amibamae.gsc.velocity;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertThrows;

import com.moandjiezana.toml.Toml;
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Set;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

class WakeConfigTest {
  @TempDir Path dir;

  private String settings() {
    String root = dir.toString().replace('\\', '/');
    return """
        [wake]
        enabled = true
        world = "survival"
        server-id = "reference-paper"
        backup-id = "selected"
        controller-port = 1234
        backend-port = 1235
        token-file = "%s/key"
        request-file = "%s/request.json"
        allowed-players = ["2f119bfe-a6bb-3983-8c44-17ec4196e6b4"]
        """.formatted(root, root);
  }

  private WakeConfig parse(String source) {
    return WakeConfig.parse(new Toml().read(source));
  }

  @Test
  void noImplicitWakeOrCommandAlias() {
    assertNull(parse("[routing]\n"));
    assertNull(parse("[wake]\nenabled = false\n"));
    WakeConfig config = parse(settings());
    assertEquals("", config.hostname());
    assertFalse(config.alias());
    assertFalse(config.offlineClients());
  }

  @Test
  void refusesUnscopedAccessAndUnsafeDestinations() {
    invalid(settings().replace("allowed-players", "ignored"), "wake requires an explicit player allowlist");
    invalid(settings().replace("1234", "65536"), "invalid wake.controller-port");
    invalid(settings().replace("reference-paper", "../server"), "invalid wake.server-id");
    invalid(settings().replace("survival", "World"), "invalid wake backend name");
    invalid(settings() + "hostname = \"*.test\"\n", "invalid wake hostname");
  }

  private void invalid(String source, String message) {
    assertEquals(message, assertThrows(IllegalArgumentException.class, () -> parse(source)).getMessage());
  }

  @Test
  void requiresDedicatedLocalRoute() {
    BridgeConfig bridge = BridgeConfig.parse(new Toml().read("""
        [bridge]
        token-file = "example"
        proxy-instance-id = "local"
        [routing]
        fallback = "lobby"
        [tls]
        enabled = false
        """));
    WakeConfig config = parse(settings());
    config.validate(bridge, Set.of("lobby"), true);
    assertThrows(IllegalArgumentException.class, () -> config.validate(bridge, Set.of("lobby"), false));
    assertThrows(IllegalArgumentException.class, () -> config.validate(bridge, Set.of(), true));
    assertThrows(IllegalArgumentException.class, () -> config.validate(bridge, Set.of("lobby", "Survival"), true));
  }

  @Test
  void checksImmutableRequestBeforeAnyNetworkCall() throws IOException {
    WakeConfig config = parse(settings());
    String body = """
        {"operation_type":"server.provision","parameters":{"environment_id":"staging",
        "server_id":"reference-paper","restore_backup_id":"selected"}}
        """;
    for (String field : Set.of("server.provision", "staging", "reference-paper", "selected")) {
      Files.writeString(config.requestFile(), body.replace(field, "other"));
      assertThrows(IOException.class, () -> new ProvisionClient(config, new byte[0]));
    }
    Files.writeString(config.requestFile(), "x".repeat(65537));
    assertThrows(IOException.class, () -> new ProvisionClient(config, new byte[0]));
  }
}
