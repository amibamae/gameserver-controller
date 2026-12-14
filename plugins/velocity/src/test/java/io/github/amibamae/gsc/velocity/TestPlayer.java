package io.github.amibamae.gsc.velocity;

import com.velocitypowered.api.proxy.Player;
import java.lang.reflect.Proxy;
import java.util.Optional;
import java.util.UUID;

/** A distinct synthetic Velocity connection for an account. */
final class TestPlayer {
  private TestPlayer() {}

  static Player connection(UUID account) {
    return connection(account, true);
  }

  static Player connection(UUID account, boolean active) {
    return (Player) Proxy.newProxyInstance(Player.class.getClassLoader(), new Class<?>[] {Player.class},
        (player, method, args) -> switch (method.getName()) {
          case "getUniqueId" -> account;
          case "isActive" -> active;
          case "getCurrentServer" -> Optional.empty();
          case "equals" -> player == args[0];
          case "hashCode" -> System.identityHashCode(player);
          case "toString" -> "test player connection";
          default -> throw new UnsupportedOperationException(method.getName());
        });
  }
}
