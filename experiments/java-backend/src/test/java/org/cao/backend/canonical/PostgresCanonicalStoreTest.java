package org.cao.backend.canonical;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.nio.file.Files;
import java.nio.file.Path;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.Callable;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import org.cao.backend.operational.PostgresEndpoint;
import org.cao.backend.operational.TestPostgres;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.TestInstance;
import org.junit.jupiter.api.io.TempDir;

/**
 * Exercises the canonical adapter against a disposable loopback PostgreSQL with the runtime role
 * limited to the grants in {@code server/postgres/canonical-grants.sql}. The suite fails, never
 * skips, when PostgreSQL binaries are unavailable.
 */
@TestInstance(TestInstance.Lifecycle.PER_CLASS)
class PostgresCanonicalStoreTest {
    private TestPostgres pg;
    private PostgresEndpoint owner;
    private PostgresEndpoint runtime;

    @BeforeAll
    void startDatabase() throws Exception {
        pg = TestPostgres.start();
        owner = pg.endpoint();
        exec(owner, "CREATE ROLE cao_runtime LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE",
            "REVOKE CREATE ON SCHEMA public FROM PUBLIC, cao_runtime");
        runtime = PostgresEndpoint.parse(pg.url(TestPostgres.RUNTIME, "postgres"));
        CanonicalBootstrap.provision(owner);
        // Mirrors server/postgres/canonical-grants.sql for the tables this backend owns.
        exec(owner, "GRANT SELECT, INSERT, UPDATE ON cao_state TO cao_runtime",
            "GRANT SELECT, INSERT, UPDATE, DELETE ON repositories, campaigns, workflows TO cao_runtime");
    }

    @AfterAll
    void stopDatabase() throws Exception {
        pg.close();
    }

    private static void exec(PostgresEndpoint endpoint, String... statements) throws SQLException {
        try (Connection c = DriverManager.getConnection(endpoint.jdbcUrl(), endpoint.connectionProperties());
             Statement s = c.createStatement()) {
            for (String statement : statements) {
                s.execute(statement);
            }
        }
    }

    private static long count(PostgresEndpoint endpoint, String sql) throws SQLException {
        try (Connection c = DriverManager.getConnection(endpoint.jdbcUrl(), endpoint.connectionProperties());
             Statement s = c.createStatement(); ResultSet r = s.executeQuery(sql)) {
            r.next();
            return r.getLong(1);
        }
    }

    private PostgresCanonicalStore store(String namespace) {
        return PostgresCanonicalStore.open(runtime, namespace);
    }

    @Test
    void unprovisionedStorageFailsClosed() throws Exception {
        try (TestPostgres other = TestPostgres.start()) {
            assertThrows(CanonicalException.class,
                () -> PostgresCanonicalStore.open(other.endpoint(), "ns"));
        }
        assertThrows(CanonicalException.class, () -> PostgresCanonicalStore.open(runtime, " "));
    }

    @Test
    void emptyNamespaceReportsUnpublishedState() {
        CanonicalState state = store("never-ingested").state();
        assertFalse(state.ready());
        assertEquals(0, state.revision());
        assertTrue(state.evaluatedAt().isEmpty());
    }

    @Test
    void ingestPublishesTypedRowsAndIsIdempotentForTheSameContent(@TempDir Path dir) throws Exception {
        SnapshotFixture.standard(dir).write();
        PostgresCanonicalStore store = store("ns-publish");
        CanonicalStore.IngestResult first = store.ingest(dir, false);
        assertTrue(first.published());
        CanonicalState state = first.state();
        assertTrue(state.ready());
        assertEquals(1, state.revision());
        assertEquals(Instant.parse("2026-03-02T10:30:00.250Z"), state.evaluatedAt().orElseThrow());
        assertEquals(2, state.counts().get("$repositories"));
        assertEquals(1, state.counts().get("$campaigns"));
        assertEquals(2, state.counts().get("$workflows"));

        assertEquals(1, count(owner, "SELECT count(*) FROM repositories WHERE namespace = 'ns-publish' "
            + "AND id = 'repository:octo%2Fapi' AND owner = 'Octo' AND name = 'API' "
            + "AND repository_link_object AND repository_link_relation = 'repository' "
            + "AND repository_link_href = 'https://github.com/Octo/API' "
            + "AND repository_link_label = 'View repository' AND visibility = 'private' "
            + "AND observed_at = '2026-03-02T10:30:00.250Z'"));
        assertEquals(1, count(owner, "SELECT count(*) FROM campaigns WHERE namespace = 'ns-publish' "
            + "AND worker_count = 3 AND rollout_percent = 12.5 AND enabled"));
        // A workflow's campaign slug resolves to the declared campaign through the relationship.
        assertEquals(1, count(owner, "SELECT count(*) FROM workflows w JOIN campaigns c ON "
            + "c.namespace = w.namespace AND c.id = w.campaign_id WHERE w.namespace = 'ns-publish'"));
        // Presence bits distinguish an absent field from a stored one (visibility is bit 14).
        assertEquals(1, count(owner, "SELECT count(*) FROM repositories WHERE namespace = 'ns-publish' "
            + "AND id = 'repository:octo%2Fweb' AND get_bit(present_fields, 14) = 0"));

        CanonicalStore.IngestResult again = store.ingest(dir, false);
        assertFalse(again.published());
        assertEquals(1, again.state().revision());
        CanonicalStore.IngestResult forced = store.ingest(dir, true);
        assertTrue(forced.published());
        assertEquals(2, forced.state().revision());
        assertEquals(first.state().dataRevision(), forced.state().dataRevision());
    }

    @Test
    void changedContentReplacesTheWholeNamespace(@TempDir Path dir) throws Exception {
        SnapshotFixture.standard(dir).write();
        PostgresCanonicalStore store = store("ns-replace");
        store.ingest(dir, false);
        String record = SnapshotFixture.record("repositories",
            "{\"id\":\"repository:only%2Fone\",\"owner\":\"only\",\"name\":\"one\"}");
        SnapshotFixture.standard(dir).runShard(record).write();
        CanonicalStore.IngestResult next = store.ingest(dir, false);
        assertTrue(next.published());
        assertEquals(2, next.state().revision());
        assertEquals(1, next.state().counts().get("$repositories"));
        assertEquals(0, next.state().counts().get("$workflows"));
    }

    @Test
    void failedIngestionLeavesThePreviousPublicationUntouched(@TempDir Path dir) throws Exception {
        SnapshotFixture.standard(dir).write();
        PostgresCanonicalStore store = store("ns-atomic");
        CanonicalState before = store.ingest(dir, false).state();

        // A workflow naming a repository the snapshot never declares breaks the relationship.
        SnapshotFixture.standard(dir).runShard(SnapshotFixture.record("workflows",
            "{\"id\":\"workflow:orphan\",\"repositoryId\":\"repository:missing\"}")).write();
        CanonicalException orphan = assertThrows(CanonicalException.class, () -> store.ingest(dir, false));
        assertTrue(orphan.getMessage().contains("missing parent"), orphan.getMessage());

        String repo = SnapshotFixture.record("repositories", "{\"id\":\"repository:dup%2Fdup\"}");
        SnapshotFixture.standard(dir).runShard(repo, repo).write();
        assertTrue(assertThrows(CanonicalException.class, () -> store.ingest(dir, false))
            .getMessage().contains("duplicate"));

        // A mistyped field is rejected after an earlier valid row was already written.
        SnapshotFixture.standard(dir).runShard(SnapshotFixture.record("repositories",
            "{\"id\":\"repository:ok%2Fok\"}"), SnapshotFixture.record("repositories",
            "{\"id\":\"repository:bad%2Fbad\",\"name\":7}")).write();
        assertThrows(CanonicalException.class, () -> store.ingest(dir, false));

        assertEquals(before, store.state());
        assertEquals(2, count(owner, "SELECT count(*) FROM repositories WHERE namespace = 'ns-atomic'"));
        assertEquals(1, count(owner, "SELECT revision FROM cao_state WHERE namespace = 'ns-atomic'"));
    }

    @Test
    void tamperedShardNeverReachesTheDatabase(@TempDir Path dir) throws Exception {
        SnapshotFixture.standard(dir).write();
        Files.writeString(dir.resolve(SnapshotFixture.RUNS), SnapshotFixture.shard("runs"));
        PostgresCanonicalStore store = store("ns-tamper");
        assertThrows(CanonicalException.class, () -> store.ingest(dir, false));
        assertFalse(store.state().ready());
        assertEquals(0, count(owner, "SELECT count(*) FROM cao_state WHERE namespace = 'ns-tamper'"));
    }

    @Test
    void namespacesAreIsolated(@TempDir Path dir) throws Exception {
        SnapshotFixture.standard(dir).write();
        store("ns-iso-a").ingest(dir, false);
        assertFalse(store("ns-iso-b").state().ready());
        store("ns-iso-b").ingest(dir, false);
        SnapshotFixture.standard(dir).runShard().write();
        store("ns-iso-b").ingest(dir, false);
        assertEquals(2, store("ns-iso-a").state().counts().get("$repositories"));
        assertEquals(0, store("ns-iso-b").state().counts().get("$repositories"));
    }

    @Test
    void concurrentIngestionsSerializeOnTheNamespaceWriterLock(@TempDir Path dir) throws Exception {
        SnapshotFixture.standard(dir).write();
        PostgresCanonicalStore store = store("ns-race");
        ExecutorService pool = Executors.newFixedThreadPool(4);
        try {
            List<Callable<CanonicalStore.IngestResult>> work =
                Collections.nCopies(4, () -> store.ingest(dir, false));
            long published = 0;
            for (Future<CanonicalStore.IngestResult> f : pool.invokeAll(work)) {
                published += f.get().published() ? 1 : 0;
            }
            // Identical content publishes once; the others observe the winner under the lock.
            assertEquals(1, published);
            assertEquals(1, store.state().revision());
            assertEquals(2, count(owner, "SELECT count(*) FROM repositories WHERE namespace = 'ns-race'"));
        } finally {
            pool.shutdownNow();
        }
    }

    @Test
    void runtimeLoginCannotRunDdlAndBootstrapIsIdempotent() throws Exception {
        assertThrows(SQLException.class, () -> exec(runtime, "CREATE TABLE cao_runtime_ddl (id int)"));
        assertThrows(SQLException.class, () -> exec(runtime, "DROP TABLE repositories"));
        CanonicalBootstrap.provision(owner);
    }
}
