package io.github.amibamae.gsc.velocity;

import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.time.Duration;
import java.time.Instant;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.TimeUnit;

/** Loopback-only client for a single staging world. */
final class ProvisionClient {
  private final String serverPath;
  private static final Set<String> ACTIVE = Set.of("pending", "running", "waiting", "reconciling");
  private final HttpClient http = HttpClient.newBuilder().proxy(HttpClient.Builder.NO_PROXY)
      .connectTimeout(Duration.ofSeconds(2)).build();
  private final URI origin;
  private final PinnedRequest request;
  private record PinnedRequest(String body, String adapterId) {}
  private final String authorization;
  private final WakeConfig config;

  ProvisionClient(WakeConfig config, byte[] token) throws IOException {
    this.config = config;
    origin = URI.create("http://127.0.0.1:" + config.controllerPort());
    serverPath = "/v1/servers/" + config.serverId();
    authorization = "Bearer " + new String(token, StandardCharsets.UTF_8);
    request = readRequest(config);
  }

  private PinnedRequest readRequest(WakeConfig wake) throws IOException {
    require(Files.isRegularFile(wake.requestFile(), LinkOption.NOFOLLOW_LINKS));
    try (var input = Files.newInputStream(wake.requestFile(), LinkOption.NOFOLLOW_LINKS)) {
      byte[] bytes = input.readNBytes(65537);
      require(bytes.length <= 65536);
      String json = new String(bytes, StandardCharsets.UTF_8);
      JsonObject request = JsonParser.parseString(json).getAsJsonObject();
      require("server.provision".equals(field(request, "operation_type")));
      require(target(request.getAsJsonObject("parameters")) && wake.backupId().equals(backup(request)));
      String adapter = field(request.getAsJsonObject("parameters"), "hosting_adapter_id");
      require(!adapter.isBlank());
      return new PinnedRequest(json, adapter);
    } catch (RuntimeException invalid) {
      throw new IOException("invalid staging provision request");
    }
  }

  // Reuse only a Location this process accepted. Never infer acceptance from a server view.
  private record Accepted(String path, String previousGeneration) {}
  private Accepted accepted;
  private String submittedGeneration;
  private HttpRequest requestForGeneration;

  record Ready(String operationId, String generation, BackendRegistry.InstanceRef instance, Instant expiresAt) {
    boolean current() {
      return Instant.now().isBefore(expiresAt);
    }
  }

  Ready provision(WakeDestination destination) throws IOException, InterruptedException {
    JsonObject initial = read(serverPath);
    require(target(initial));
    String state = field(initial, "lifecycle_state");
    if ("destroyed".equals(state)) {
      String previous = field(initial, "data_generation_id");
      require(!previous.isBlank());
      if (accepted == null || !previous.equals(accepted.previousGeneration())) {
        accepted = null;
        accepted = new Accepted(submit(previous), previous);
      }
    } else {
      require("ready".equals(state) && accepted != null);
    }
    String backup = config.backupId();
    String path = accepted.path();
    String id = path.substring("/v1/operations/".length());
    destination.begin(id);
    JsonObject result = awaitSuccess(path, id, backup);
    JsonObject server = read(serverPath);
    verifyReady(server, id, accepted.previousGeneration());
    return verifyRestore(result, server, id, backup);
  }

  private HttpRequest provisionRequest() {
    return request(serverPath + "/operations")
        .header("Content-Type", "application/json")
        .header("Idempotency-Key", UUID.randomUUID().toString())
        .POST(HttpRequest.BodyPublishers.ofString(request.body())).build();
  }

  private String submit(String previous) throws IOException, InterruptedException {
    // Even if both replies are lost, a later join must not mint a new key for the same generation.
    if (!previous.equals(submittedGeneration)) {
      requestForGeneration = provisionRequest();
      submittedGeneration = previous;
    }
    HttpRequest post = requestForGeneration;
    HttpResponse<Void> response;
    try {
      response = http.send(post, HttpResponse.BodyHandlers.discarding());
    } catch (IOException lost) {
      // Replay only our own immutable request once. An HTTP conflict never supplies a wake ID.
      response = http.send(post, HttpResponse.BodyHandlers.discarding());
    }
    require(response.statusCode() == 202);
    String path = response.headers().firstValue("Location").orElse("");
    require(path.matches("/v1/operations/[A-Za-z0-9_-]{1,200}"));
    return path;
  }

  private JsonObject awaitSuccess(String path, String id, String backup) throws IOException, InterruptedException {
    long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(25);
    do {
      JsonObject op = read(path);
      require(id.equals(field(op, "operation_id")) && "server.provision".equals(field(op, "operation_type")));
      require(target(op.getAsJsonObject("target")) && backup.equals(backup(op.getAsJsonObject("request_snapshot"))));
      String status = field(op, "status");
      if (status.equals("succeeded")) {
        return op.getAsJsonObject("result");
      }
      require(ACTIVE.contains(status));
      Thread.sleep(100);
    } while (System.nanoTime() < deadline);
    throw new IOException("operation deadline");
  }

  private void verifyReady(JsonObject server, String id, String previous) throws IOException {
    require(target(server) && "ready".equals(field(server, "lifecycle_state")));
    require(id.equals(field(server, "last_operation_id")) && server.get("instance_ref").isJsonObject());
    String generation = field(server, "data_generation_id");
    require("known".equals(field(server, "data_generation_status")));
    require(!generation.isBlank() && !previous.equals(generation));
  }

  private Ready verifyRestore(JsonObject result, JsonObject server, String id, String backup) throws IOException {
    require("server.provision".equals(field(result, "operation_type")));
    JsonObject data = result.getAsJsonObject("operation_data");
    require(target(data) && "ready".equals(field(data, "lifecycle_state")));
    require(backup.equals(field(data, "restored_backup_id")));
    require(field(server, "data_generation_id").equals(field(data, "data_generation_id")));
    JsonObject instance = server.getAsJsonObject("instance_ref");
    require(instance.equals(data.get("instance_ref")));
    JsonObject assertion = data.getAsJsonObject("readiness_assertion");
    require(target(assertion) && instance.equals(assertion.get("instance_ref")));
    Instant observed = Instant.parse(field(assertion, "observed_at"));
    var ref = BridgeService.parseInstanceRef(instance);
    require("staging".equals(ref.environmentId()) && "instance".equals(ref.resourceKind()));
    require(ref.adapterId().equals(request.adapterId()));
    Ready ready = new Ready(id, field(server, "data_generation_id"), ref, Instant.parse(field(assertion, "expires_at")));
    require(!observed.isAfter(Instant.now()) && ready.current());
    return ready;
  }

  // A successful ping may race a new lifecycle operation or a replacement VM.
  void recheck(Ready ready) throws IOException, InterruptedException {
    JsonObject server = read(serverPath);
    verifyReady(server, ready.operationId(), accepted.previousGeneration());
    require(ready.generation().equals(field(server, "data_generation_id")));
    require(ready.instance().equals(BridgeService.parseInstanceRef(server.getAsJsonObject("instance_ref"))));
    require(ready.current());
  }

  private boolean target(JsonObject object) {
    return "staging".equals(field(object, "environment_id")) && config.serverId().equals(field(object, "server_id"));
  }

  private static String backup(JsonObject request) {
    return field(request.getAsJsonObject("parameters"), "restore_backup_id");
  }

  private static String field(JsonObject object, String name) {
    return object.get(name).getAsString();
  }

  private JsonObject read(String path) throws IOException, InterruptedException {
    HttpResponse<String> response = http.send(request(path).GET().build(), HttpResponse.BodyHandlers.ofString());
    require(response.statusCode() == 200);
    return JsonParser.parseString(response.body()).getAsJsonObject();
  }

  private HttpRequest.Builder request(String path) {
    return HttpRequest.newBuilder(origin.resolve(path)).timeout(Duration.ofSeconds(5))
        .header("Authorization", authorization);
  }

  private static void require(boolean ok) throws IOException {
    if (!ok) {
      throw new IOException("unconfirmed provision");
    }
  }
}
