package io.github.amibamae.gsc.velocity;

import io.github.amibamae.gsc.velocity.BackendRegistry.Backend;
import io.github.amibamae.gsc.velocity.BackendRegistry.InstanceRef;
import io.github.amibamae.gsc.velocity.BackendRegistry.Registration;
import java.util.Optional;
import java.util.concurrent.TimeUnit;

/**
 * A controller registration for one accepted wake. Never persist it or advertise
 * it to the generic router. A replacement invalidates even an identical address.
 */
final class WakeDestination {
  private final String world;
  private final BackendAddress pinned;
  private Backend registration;
  private boolean accepting;
  private String operation;

  WakeDestination(String world, BackendAddress pinned) {
    this.world = world;
    this.pinned = pinned;
  }

  boolean owns(String id) {
    return world.equals(id);
  }

  synchronized Optional<Backend> view() {
    return Optional.ofNullable(registration);
  }

  // Called only after obtaining a 202 Location, also for a fresh warm-join check.
  synchronized void begin(String operationId) {
    operation = operationId;
    registration = null;
    accepting = true;
  }

  synchronized Optional<String> pendingOperation() {
    return accepting && registration == null ? Optional.of(operation) : Optional.empty();
  }

  synchronized void register(InstanceRef instance, BackendAddress address) {
    if (!accepting || !pinned.equals(address) || !"staging".equals(instance.environmentId())
        || !"instance".equals(instance.resourceKind())) {
      throw new BridgeException(409, "backend_not_managed", "Registration does not match the pending staging route.");
    }
    registration = new Backend(world, Registration.REGISTERED, instance, address, false, null);
    notifyAll();
  }

  synchronized void drain() {
    if (registration == null) {
      throw new BridgeException(404, "backend_not_found", "Backend is not registered.");
    }
    registration = new Backend(world, Registration.DRAINING, registration.instance(), pinned, false, null);
    accepting = false;
    notifyAll();
  }

  synchronized void clear() {
    registration = null;
    accepting = false;
    notifyAll();
  }

  record Permit(ProvisionClient.Ready ready, Backend backend) {}

  synchronized Permit await(ProvisionClient.Ready ready) throws InterruptedException {
    long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(2);
    while (accepting && registration == null && ready.current()) {
      long remaining = deadline - System.nanoTime();
      if (remaining <= 0) {
        break;
      }
      TimeUnit.NANOSECONDS.timedWait(this, remaining);
    }
    Permit permit = new Permit(ready, registration);
    return current(permit) ? permit : null;
  }

  synchronized boolean current(Permit permit) {
    // Compare the immutable registration by identity, including across remove/re-add.
    return accepting && registration != null && permit != null && permit.backend() == registration
        && operation.equals(permit.ready().operationId())
        && registration.instance().equals(permit.ready().instance()) && permit.ready().current();
  }
}
