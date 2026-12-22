package io.github.amibamae.gsc.velocity;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.github.amibamae.gsc.velocity.BackendRegistry.InstanceRef;
import io.github.amibamae.gsc.velocity.BackendRegistry.Registration;
import java.time.Instant;
import org.junit.jupiter.api.Test;

class WakeDestinationTest {
  private static final BackendAddress PIN = new BackendAddress("127.0.0.1", 25566);
  private static final InstanceRef VM = new InstanceRef("hosting.reference", "staging", "instance", "replacement");
  private static final String REFUSAL = "Registration does not match the pending staging route.";
  private final WakeDestination destination = new WakeDestination("survival", PIN);

  private ProvisionClient.Ready ready() {
    return new ProvisionClient.Ready("operation", "restored", VM, Instant.now().plusSeconds(30));
  }

  private void refused(InstanceRef instance, BackendAddress address) {
    BridgeException failure = assertThrows(BridgeException.class, () -> destination.register(instance, address));
    assertEquals(409, failure.status);
    assertEquals(REFUSAL, failure.getMessage());
    assertTrue(destination.view().isEmpty());
  }

  @Test
  void publishesOnlyAnOutstandingAcceptedOperation() throws InterruptedException {
    assertTrue(destination.pendingOperation().isEmpty());
    destination.begin("operation");
    assertEquals("operation", destination.pendingOperation().orElseThrow());
    destination.register(VM, PIN);
    assertTrue(destination.pendingOperation().isEmpty());
    destination.begin("replacement");
    destination.register(VM, PIN);
    assertNull(destination.await(ready()));
    destination.clear();
    assertTrue(destination.pendingOperation().isEmpty());
  }

  @Test
  void requiresActiveWakeAndExactPinnedEndpoint() {
    refused(VM, PIN);
    destination.begin("operation");
    refused(VM, new BackendAddress("127.0.0.1", 25567));
    refused(VM, new BackendAddress("localhost", PIN.port()));
    refused(VM, new BackendAddress("192.0.2.1", PIN.port()));
    refused(new InstanceRef(VM.adapterId(), "production", "instance", VM.externalId()), PIN);
    refused(new InstanceRef(VM.adapterId(), "staging", "volume", VM.externalId()), PIN);
  }

  @Test
  void externalIdAloneDoesNotIdentifyAnInstance() throws InterruptedException {
    destination.begin("operation");
    destination.register(new InstanceRef("hosting.other", "staging", "instance", VM.externalId()), PIN);
    assertNull(destination.await(ready()));
  }

  @Test
  void identicalReregistrationCannotReuseAProbe() throws InterruptedException {
    destination.begin("operation");
    destination.register(VM, PIN);
    var old = destination.await(ready());
    assertTrue(destination.current(old));
    destination.register(VM, PIN);
    assertFalse(destination.current(old));
    var fresh = destination.await(ready());
    assertTrue(destination.current(fresh));
    destination.begin("operation");
    assertTrue(destination.view().isEmpty());
    assertFalse(destination.current(fresh));
  }

  @Test
  void drainAndUnregisterRevokeOutstandingTransfers() throws InterruptedException {
    destination.begin("operation");
    destination.register(VM, PIN);
    var permit = destination.await(ready());
    destination.drain();
    assertEquals(Registration.DRAINING, destination.view().orElseThrow().registration());
    assertFalse(destination.current(permit));
    destination.clear();
    assertEquals("Backend is not registered.", assertThrows(BridgeException.class, destination::drain).getMessage());
    refused(VM, PIN);
    destination.begin("operation");
    destination.register(VM, PIN);
    var next = destination.await(ready());
    destination.clear();
    assertFalse(destination.current(next));
  }

  @Test
  void expiredReadinessCannotAuthorizeAProbe() throws InterruptedException {
    destination.begin("operation");
    destination.register(VM, PIN);
    assertNull(destination.await(new ProvisionClient.Ready("operation", "restored", VM, Instant.EPOCH)));
  }
}
