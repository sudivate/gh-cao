package org.cao.backend.canonical;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.ByteArrayOutputStream;
import java.io.PrintStream;
import java.nio.file.Files;
import java.nio.file.Path;
import java.sql.Connection;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import org.cao.backend.operational.PostgresEndpoint;
import org.cao.backend.operational.TestPostgres;
import org.junit.jupiter.api.AfterAll;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.TestInstance;
import org.junit.jupiter.api.io.TempDir;

/** Real PostgreSQL (disposable loopback instance): publication, atomicity, fail-closed open, privileges. */
@TestInstance(TestInstance.Lifecycle.PER_CLASS)
class PostgresCanonicalStoreTest {
    private TestPostgres pg;
    private PostgresEndpoint owner;
    private PostgresEndpoint runtime;

    @TempDir
    Path dir;

    @BeforeAll
    void start() throws Exception {
        pg = TestPostgres.start();
        owner = PostgresEndpoint.parse(pg.url(TestPostgres.OWNER, "postgres"));
        try (Connection c = owner.connect(); Statement s = c.createStatement()) {
            s.execute("CREATE ROLE cao_runtime LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE");
            s.execute("REVOKE CREATE ON SCHEMA public FROM PUBLIC, cao_runtime");
        }
        runtime = PostgresEndpoint.parse(pg.url(TestPostgres.RUNTIME, "postgres"));
        CanonicalBootstrap.provision(owner, "ns-a");
        CanonicalBootstrap.provision(owner, "ns-b");
        CanonicalBootstrap.provision(owner, "ns-empty");
        CanonicalBootstrap.grantRuntime(owner, "cao_runtime");
    }

    @AfterAll
    void stop() throws Exception {
        pg.close();
    }

    private long count(String table, String namespace) throws SQLException {
        try (Connection c = owner.connect(); Statement s = c.createStatement();
             ResultSet r = s.executeQuery("SELECT count(*) FROM " + table + " WHERE namespace = '"
                 + namespace + "'")) {
            r.next();
            return r.getLong(1);
        }
    }

    private Path snapshot(String name, String completedAt) throws Exception {
        Path d = Files.createDirectory(dir.resolve(name));
        ShardFixture.standard(d, completedAt);
        return d;
    }

    @Test
    void unprovisionedNamespaceFailsClosedAndRuntimeCreatesNothing() throws Exception {
        CanonicalStoreException e = assertThrows(CanonicalStoreException.class,
            () -> PostgresCanonicalStore.open(runtime, "never"));
        assertTrue(e.getMessage().contains("not provisioned"));
        assertEquals(0, count("cao_canonical_state", "never"));
    }

    @Test
    void provisionedButUnpublishedNamespaceReportsNoData() {
        CanonicalState state = PostgresCanonicalStore.open(runtime, "ns-empty").state();
        assertFalse(state.ready());
        assertTrue(state.evaluatedAt().isEmpty());
    }

    @Test
    void publishStoresRowsAndDrivesStateFromTheNewestSourceTimestamp() throws Exception {
        PostgresCanonicalStore store = PostgresCanonicalStore.open(runtime, "ns-a");
        CanonicalSnapshot snap = CanonicalSnapshot.read(snapshot("first", "2026-10-02T14:25:38.957Z"));
        CanonicalState state = store.publish(snap, false);
        assertTrue(state.ready());
        assertEquals(snap.dataRevision(), state.dataRevision());
        assertEquals(Instant.parse("2026-10-02T14:25:38.957Z"), state.evaluatedAt().orElseThrow());
        assertEquals(Map.of("repositories", 1L, "workflows", 1L, "runs", 1L), state.counts());
        try (Connection c = owner.connect(); Statement s = c.createStatement();
             ResultSet r = s.executeQuery("SELECT attempt, conclusion, model_id, run_at, "
                 + "present_fields::text FROM cao_canonical_runs WHERE namespace = 'ns-a'")) {
            assertTrue(r.next());
            assertEquals(2, r.getLong(1));
            assertEquals(null, r.getString(2));
            assertEquals(null, r.getString(3));
            assertEquals(Instant.parse("2026-10-02T14:25:38.957Z"),
                r.getObject(4, java.time.OffsetDateTime.class).toInstant());
            assertEquals('1', r.getString(5).charAt(7));
            assertEquals('0', r.getString(5).charAt(13));
        }
    }

    @Test
    void identicalRevisionIsIdempotentAndForceRepublishes() throws Exception {
        PostgresCanonicalStore store = PostgresCanonicalStore.open(runtime, "ns-a");
        CanonicalSnapshot snap = CanonicalSnapshot.read(snapshot("idem", "2026-10-04T00:00:00Z"));
        long first = store.publish(snap, false).revision();
        CanonicalState again = store.publish(snap, false);
        assertEquals(first, again.revision());
        assertEquals(first + 1, store.publish(snap, true).revision());
        assertEquals(1, count("cao_canonical_runs", "ns-a"));
    }

    @Test
    void brokenRelationshipsRollBackAndThePreviousDatasetStaysActive() throws Exception {
        PostgresCanonicalStore store = PostgresCanonicalStore.open(runtime, "ns-a");
        CanonicalState before = store.publish(CanonicalSnapshot.read(snapshot("good", "2026-10-05T00:00:00Z")),
            true);
        Path bad = Files.createDirectory(dir.resolve("bad"));
        new ShardFixture(bad).shard("gh-aw-logs-runs/a.jsonl", 39, List.of(
            ShardFixture.repository(ShardFixture.REPO, "2026-10-09T00:00:00Z"),
            ShardFixture.run("github:run:octo/api:7", ShardFixture.REPO, "github:workflow:missing",
                "2026-10-09T00:00:00Z"))).writeManifest();
        CanonicalStoreException e = assertThrows(CanonicalStoreException.class,
            () -> store.publish(CanonicalSnapshot.read(bad), false));
        assertTrue(e.getMessage().contains("23503"), e.getMessage());
        CanonicalState after = store.state();
        assertEquals(before.revision(), after.revision());
        assertEquals(before.dataRevision(), after.dataRevision());
        assertEquals(before.evaluatedAt(), after.evaluatedAt());
        assertEquals(1, count("cao_canonical_runs", "ns-a"));
    }

    @Test
    void duplicateIdentitiesInOneSnapshotAreRejectedWithoutPartialState() throws Exception {
        PostgresCanonicalStore store = PostgresCanonicalStore.open(runtime, "ns-a");
        CanonicalState before = store.state();
        Path dup = Files.createDirectory(dir.resolve("dup"));
        new ShardFixture(dup).shard("gh-aw-logs-runs/a.jsonl", 39, List.of(
            ShardFixture.repository(ShardFixture.REPO, "2026-10-09T00:00:00Z"),
            ShardFixture.repository(ShardFixture.REPO, "2026-10-09T00:00:00Z"))).writeManifest();
        CanonicalStoreException e = assertThrows(CanonicalStoreException.class,
            () -> store.publish(CanonicalSnapshot.read(dup), true));
        assertTrue(e.getMessage().contains("23505"), e.getMessage());
        assertEquals(before.revision(), store.state().revision());
    }

    @Test
    void namespacesAreIsolated() throws Exception {
        PostgresCanonicalStore a = PostgresCanonicalStore.open(runtime, "ns-a");
        PostgresCanonicalStore b = PostgresCanonicalStore.open(runtime, "ns-b");
        a.publish(CanonicalSnapshot.read(snapshot("iso", "2026-10-06T00:00:00Z")), true);
        long publishedBefore = b.state().revision();
        b.publish(CanonicalSnapshot.read(snapshot("iso-b", "2026-10-07T00:00:00Z")), true);
        assertEquals(1, count("cao_canonical_runs", "ns-a"));
        assertEquals(1, count("cao_canonical_runs", "ns-b"));
        assertEquals(publishedBefore + 1, b.state().revision());
        assertEquals(Instant.parse("2026-10-06T00:00:00Z"), a.state().evaluatedAt().orElseThrow());
    }

    @Test
    void runtimeLoginHasNoDdlOrNamespaceDeleteAuthority() throws Exception {
        try (Connection c = runtime.connect(); Statement s = c.createStatement()) {
            assertThrows(SQLException.class, () -> s.execute("CREATE TABLE rogue(x int)"));
            assertThrows(SQLException.class,
                () -> s.execute("DELETE FROM cao_canonical_state WHERE namespace = 'ns-a'"));
            assertThrows(SQLException.class,
                () -> s.execute("UPDATE cao_canonical_state SET layout = 1 WHERE namespace = 'ns-a'"));
            assertThrows(SQLException.class, () -> s.execute("DROP TABLE cao_canonical_runs"));
        }
    }

    @Test
    void grantRejectsUnsafeRoleNames() {
        assertThrows(CanonicalStoreException.class,
            () -> CanonicalBootstrap.grantRuntime(owner, "x\"; DROP TABLE cao_canonical_runs; --"));
        assertThrows(CanonicalStoreException.class, () -> CanonicalBootstrap.grantRuntime(owner, null));
    }

    @Test
    void operatorCommandProvisionsAndIngestsAndRejectsBadInput() throws Exception {
        ByteArrayOutputStream captured = new ByteArrayOutputStream();
        PrintStream out = new PrintStream(captured, true, java.nio.charset.StandardCharsets.UTF_8);
        Map<String, String> env = Map.of("CAO_POSTGRES_URL", pg.url(TestPostgres.RUNTIME, "postgres"),
            "CAO_DATABASE_NAMESPACE", "ns-b");
        assertEquals(0, CanonicalMain.run(new String[] {"ingest",
            snapshot("cli", "2026-10-08T00:00:00Z").toString()}, env, out));
        assertTrue(captured.toString(java.nio.charset.StandardCharsets.UTF_8).contains("published revision="));
        assertEquals(1, CanonicalMain.run(new String[] {"ingest", dir.resolve("missing").toString()}, env, out));
        assertEquals(1, CanonicalMain.run(new String[] {"bogus"}, env, out));
        assertEquals(1, CanonicalMain.run(new String[] {"ingest"}, Map.of(), out));
    }
}
