package io.github.amibamae.gsc.velocity;

import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;
import java.time.Instant;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.TimeUnit;

/** Loopback-only client for a single staging world in the process fixture. */
final class ProvisionClient {
  private static final String SERVER = "/v1/servers/reference-paper";
  private static final Set<String> ACTIVE = Set.of("pending", "running", "waiting", "reconciling");
  private final HttpClient http = HttpClient.newBuilder().proxy(HttpClient.Builder.NO_PROXY)
      .connectTimeout(Duration.ofSeconds(2)).build();
  private final URI origin = URI.create("http://127.0.0.1:" + Integer.parseInt(System.getenv("GSC_TEST_PORT")));
  private final String body = System.getenv("GSC_TEST_REQUEST");

  record Ready(String operationId, Instant expiresAt) {
    boolean current() {
      return Instant.now().isBefore(expiresAt);
    }
  }

  Ready provision() throws IOException, InterruptedException {
    JsonObject initial = read(SERVER);
    require(target(initial) && "destroyed".equals(field(initial, "lifecycle_state")));
    String backup = backup(JsonParser.parseString(body).getAsJsonObject());
    require(!backup.isBlank());
    String path = submit();
    String id = path.substring("/v1/operations/".length());
    JsonObject result = awaitSuccess(path, id, backup);
    JsonObject server = read(SERVER);
    verifyReady(server, id, field(initial, "data_generation_id"));
    return verifyRestore(result, server, id, backup);
  }

  private String submit() throws IOException, InterruptedException {
    HttpRequest post = request(SERVER + "/operations")
        .header("Content-Type", "application/json")
        .header("Idempotency-Key", UUID.randomUUID().toString())
        .POST(HttpRequest.BodyPublishers.ofString(body)).build();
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

  private static void verifyReady(JsonObject server, String id, String previous) throws IOException {
    require(target(server) && "ready".equals(field(server, "lifecycle_state")));
    require(id.equals(field(server, "last_operation_id")) && server.get("instance_ref").isJsonObject());
    String generation = field(server, "data_generation_id");
    require("known".equals(field(server, "data_generation_status")));
    require(!generation.isBlank() && !previous.equals(generation));
  }

  private static Ready verifyRestore(JsonObject result, JsonObject server, String id, String backup) throws IOException {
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
    Ready ready = new Ready(id, Instant.parse(field(assertion, "expires_at")));
    require(!observed.isAfter(Instant.now()) && ready.current());
    return ready;
  }

  private static boolean target(JsonObject object) {
    return "staging".equals(field(object, "environment_id")) && "reference-paper".equals(field(object, "server_id"));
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
        .header("Authorization", "Bearer " + System.getenv("GSC_TEST_BEARER"));
  }

  private static void require(boolean ok) throws IOException {
    if (!ok) {
      throw new IOException("unconfirmed provision");
    }
  }
}
