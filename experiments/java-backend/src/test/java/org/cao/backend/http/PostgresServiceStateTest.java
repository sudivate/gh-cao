package org.cao.backend.http;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.file.Path;
import java.util.Map;
import org.cao.backend.canonical.CanonicalBootstrap;
import org.cao.backend.canonical.PostgresCanonicalStore;
import org.cao.backend.canonical.SnapshotFixtureAccess;
import org.cao.backend.operational.OperationalBootstrap;
import org.cao.backend.operational.OperationalStoreException;
import org.cao.backend.operational.PostgresEndpoint;
import org.cao.backend.operational.PostgresOperationalStore;
import org.cao.backend.operational.TestPostgres;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

/** End-to-end over loopback sockets and a real disposable PostgreSQL instance. */
class PostgresServiceStateTest {
    private static final ObjectMapper JSON = new ObjectMapper();
    private static final HttpClient CLIENT = HttpClient.newHttpClient();

    private static JsonNode get(ApiServer server, String path, int expectedStatus) throws Exception {
        HttpResponse<String> response = CLIENT.send(HttpRequest.newBuilder(
            URI.create("http://127.0.0.1:" + server.port() + path)).GET().build(),
            HttpResponse.BodyHandlers.ofString());
        assertEquals(expectedStatus, response.statusCode(), response.body());
        return JSON.readTree(response.body());
    }

    @Test
    void readinessTracksRealConnectivityAndTheCanonicalPublication(@TempDir Path snapshot)
        throws Exception {
        try (TestPostgres pg = TestPostgres.start()) {
            PostgresEndpoint endpoint = pg.endpoint();
            OperationalBootstrap.provision(endpoint, "hosted-dashboard");
            CanonicalBootstrap.provision(endpoint);
            PostgresOperationalStore store = PostgresOperationalStore.open(endpoint, "hosted-dashboard");
            PostgresCanonicalStore canonical = PostgresCanonicalStore.open(endpoint, "hosted-dashboard");
            ApiServer server = new ApiServer(new ServerConfig("127.0.0.1", 0, 1),
                new PostgresServiceState(store, canonical));
            server.start();
            try {
                JsonNode empty = get(server, "/api/readiness", 503);
                assertFalse(empty.get("ready").asBoolean());
                assertTrue(empty.get("operational").get("connected").asBoolean());
                assertFalse(empty.get("data").get("available").asBoolean());
                assertTrue(empty.get("data").get("rebuildRequired").asBoolean());
                assertEquals("unhealthy", get(server, "/api/health", 503).get("status").asText());

                SnapshotFixtureAccess.writeStandard(snapshot);
                canonical.ingest(snapshot, false);
                JsonNode ready = get(server, "/api/readiness", 200);
                assertTrue(ready.get("ready").asBoolean());
                assertTrue(ready.get("data").get("available").asBoolean());
                assertFalse(ready.get("data").get("rebuildRequired").asBoolean());
                assertEquals("2026-03-02T10:30:00.250Z", ready.get("data").get("evaluatedAt").asText());
                JsonNode health = get(server, "/api/health", 200);
                assertEquals("healthy", health.get("status").asText());
                assertEquals("2026-03-02T10:30:00.250Z", health.get("data").get("evaluatedAt").asText());

                pg.stop();
                JsonNode down = get(server, "/api/readiness", 503);
                assertFalse(down.get("operational").get("connected").asBoolean());
                assertFalse(down.get("operational").get("recoveryReady").asBoolean());
                // A lost database makes the published state unknown, not missing.
                assertFalse(down.get("data").get("available").asBoolean());
                assertFalse(down.get("data").get("rebuildRequired").asBoolean());
            } finally {
                server.stop(1);
                store.close();
            }
        }
    }

    @Test
    void startupFailsClosedForUnsafeUnprovisionedOrMissingStore() throws Exception {
        assertEquals(null, Main.openStore(Map.of()));
        assertThrows(OperationalStoreException.class,
            () -> Main.openStore(Map.of("CAO_POSTGRES_URL", "postgres://u@db.contoso.com/cao")));
        try (TestPostgres pg = TestPostgres.start()) {
            Map<String, String> env = Map.of("CAO_POSTGRES_URL", pg.endpointUrl(),
                "CAO_OPERATIONAL_NAMESPACE", "missing");
            assertThrows(OperationalStoreException.class, () -> Main.openStore(env));
            OperationalBootstrap.provision(pg.endpoint(), "canonical-ns");
            assertThrows(org.cao.backend.canonical.CanonicalException.class, () -> Main.openCanonical(
                Map.of("CAO_POSTGRES_URL", pg.endpointUrl(), "CAO_DATABASE_NAMESPACE", "canonical-ns")));
            CanonicalBootstrap.provision(pg.endpoint());
            assertEquals("canonical-ns", Main.openCanonical(Map.of("CAO_POSTGRES_URL", pg.endpointUrl(),
                "CAO_DATABASE_NAMESPACE", "canonical-ns")).namespace());
            // Operational namespace defaults to the canonical namespace when not overridden.
            try (PostgresOperationalStore store = Main.openStore(Map.of("CAO_POSTGRES_URL",
                pg.endpointUrl(), "CAO_DATABASE_NAMESPACE", "canonical-ns"))) {
                assertEquals("canonical-ns", store.namespace());
            }
        }
    }
}
