package org.cao.backend.canonical;

import com.fasterxml.jackson.databind.node.ObjectNode;
import java.io.IOException;
import java.nio.file.Path;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.sql.Types;
import java.time.Instant;
import java.time.OffsetDateTime;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import java.util.Set;
import org.cao.backend.operational.PostgresEndpoint;

/**
 * PostgreSQL adapter for canonical snapshot storage, covering the {@code repositories},
 * {@code campaigns} and {@code workflows} tables and {@code cao_state}. It follows the Go native
 * writer ({@code server/internal/postgresx/native.go}): one transaction under the shared
 * maintenance advisory lock and the per-namespace writer lock replaces the namespace's rows and
 * publishes the new revision, so a failed ingestion leaves the previous publication untouched.
 * {@link #open} never runs DDL; the schema owner provisions storage through {@link CanonicalBootstrap}.
 */
public final class PostgresCanonicalStore implements CanonicalStore {
    /** Matches {@code model.SchemaVersion} in the Go server at the recorded source SHA. */
    static final long SCHEMA_VERSION = 20;
    private static final int LOCK_A = 712083241;
    private static final int LOCK_B = 17484;
    private static final int BATCH_ROWS = 512;
    private static final int STATEMENT_TIMEOUT_SECONDS = 120;
    private static final Set<String> CLOCK_FIELDS = Set.of("observedAt", "timestamp", "createdAt",
        "startedAt", "completedAt", "updatedAt", "observed-at", "created-at", "started-at",
        "ended-at", "provenance.observedAt");
    /** Children are deleted before parents so no deferred constraint is needed to clear a namespace. */
    private static final List<String> STORAGE_ORDER = List.of("workflows", "campaigns", "repositories");

    private final PostgresEndpoint endpoint;
    private final String namespace;

    private PostgresCanonicalStore(PostgresEndpoint endpoint, String namespace) {
        this.endpoint = endpoint;
        this.namespace = namespace;
    }

    /** Opens pre-provisioned canonical storage; missing tables fail startup. */
    public static PostgresCanonicalStore open(PostgresEndpoint endpoint, String namespace) {
        if (namespace == null || namespace.isBlank() || namespace.length() > 1024
            || namespace.indexOf('\0') >= 0) {
            throw new CanonicalException("empty, oversized, or NUL-containing namespace");
        }
        PostgresCanonicalStore store = new PostgresCanonicalStore(endpoint, namespace);
        store.checkProvisioned();
        return store;
    }

    public String namespace() {
        return namespace;
    }

    private void checkProvisioned() {
        try (Connection c = connect(); PreparedStatement s = c.prepareStatement(
            "SELECT to_regclass(?) IS NOT NULL")) {
            for (String table : List.of("cao_state", "repositories", "campaigns", "workflows")) {
                s.setString(1, table);
                try (ResultSet r = s.executeQuery()) {
                    if (!r.next() || !r.getBoolean(1)) {
                        throw new CanonicalException(
                            "canonical storage requires owner-run database bootstrap");
                    }
                }
            }
        } catch (SQLException e) {
            throw new CanonicalException("canonical store unavailable (SQLSTATE " + e.getSQLState() + ")");
        }
    }

    private Connection connect() throws SQLException {
        return DriverManager.getConnection(endpoint.jdbcUrl(), endpoint.connectionProperties());
    }

    @Override
    public CanonicalState state() {
        try (Connection c = connect()) {
            c.setReadOnly(true);
            c.setAutoCommit(false);
            try (Statement iso = c.createStatement()) {
                iso.execute("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ");
            }
            CanonicalState state = readState(c, false);
            c.rollback();
            return state;
        } catch (SQLException e) {
            throw new CanonicalException("canonical state unavailable (SQLSTATE " + e.getSQLState() + ")");
        }
    }

    private CanonicalState readState(Connection c, boolean lock) throws SQLException {
        long revision;
        String dataRevision;
        Instant evaluated;
        try (PreparedStatement s = c.prepareStatement("SELECT revision, data_revision, evaluated_at "
            + "FROM cao_state WHERE namespace = ?" + (lock ? " FOR UPDATE" : ""))) {
            s.setString(1, namespace);
            try (ResultSet r = s.executeQuery()) {
                if (!r.next()) {
                    return CanonicalState.unpublished();
                }
                revision = r.getLong(1);
                dataRevision = r.getString(2);
                evaluated = r.getObject(3, OffsetDateTime.class).toInstant();
            }
        }
        if (revision <= 0) {
            return CanonicalState.unpublished();
        }
        Map<String, Integer> counts = new LinkedHashMap<>();
        for (String collection : List.of("repositories", "campaigns", "workflows")) {
            String table = CanonicalColumns.table(collection).table();
            try (PreparedStatement s = c.prepareStatement(
                "SELECT count(*) FROM " + table + " WHERE namespace = ?")) {
                s.setString(1, namespace);
                try (ResultSet r = s.executeQuery()) {
                    r.next();
                    counts.put("$" + collection, r.getInt(1));
                }
            }
        }
        return new CanonicalState(true, revision, dataRevision, Optional.of(evaluated),
            Map.copyOf(counts));
    }

    @Override
    public IngestResult ingest(Path snapshotDirectory, boolean force) {
        // Verification reads and hashes everything before the database is touched.
        CanonicalSnapshot snapshot = CanonicalSnapshot.verify(snapshotDirectory);
        try (Connection c = connect()) {
            c.setAutoCommit(false);
            try {
                IngestResult result = ingestLocked(c, snapshot, force);
                if (result.published()) {
                    c.commit();
                } else {
                    c.rollback();
                }
                return result;
            } catch (SQLException | IOException | RuntimeException e) {
                // Closing the connection aborts the open transaction and its row replacement.
                throw translate(e);
            }
        } catch (SQLException e) {
            throw new CanonicalException("canonical store unavailable (SQLSTATE " + e.getSQLState() + ")");
        }
    }

    private IngestResult ingestLocked(Connection c, CanonicalSnapshot snapshot, boolean force)
        throws SQLException, IOException {
        try (PreparedStatement lock = c.prepareStatement("SELECT pg_advisory_xact_lock_shared(?, ?)")) {
            lock.setInt(1, LOCK_A);
            lock.setInt(2, LOCK_B);
            lock.execute();
        }
        try (PreparedStatement lock = c.prepareStatement(
            "SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || ':' || ?, 0))")) {
            lock.setString(1, namespace);
            lock.execute();
        }
        try (PreparedStatement init = c.prepareStatement("INSERT INTO cao_state (namespace, revision, "
            + "workflow_subject_revision, workflow_subject_digest, data_revision, evaluated_at, "
            + "schema_version) VALUES (?, 0, 0, '', '', 'epoch', ?) ON CONFLICT (namespace) DO NOTHING")) {
            init.setString(1, namespace);
            init.setLong(2, SCHEMA_VERSION);
            init.executeUpdate();
        }
        CanonicalState current = readState(c, true);
        if (!force && current.ready() && snapshot.dataRevision().equals(current.dataRevision())) {
            return new IngestResult(current, false);
        }
        try (Statement s = c.createStatement()) {
            s.execute("SET LOCAL statement_timeout = " + (STATEMENT_TIMEOUT_SECONDS * 1000));
            s.execute("SET CONSTRAINTS ALL DEFERRED");
        }
        for (String collection : STORAGE_ORDER) {
            try (PreparedStatement delete = c.prepareStatement("DELETE FROM "
                + CanonicalColumns.table(collection).table() + " WHERE namespace = ?")) {
                delete.setString(1, namespace);
                delete.executeUpdate();
            }
        }
        try (RowWriter writer = new RowWriter(c)) {
            snapshot.feed(writer);
            writer.finish();
        }
        try (Statement s = c.createStatement()) {
            // Relationships are validated before the new revision can become visible.
            s.execute("SET CONSTRAINTS ALL IMMEDIATE");
        }
        Instant evaluated = evidenceClock(c);
        try (PreparedStatement publish = c.prepareStatement("UPDATE cao_state SET revision = "
            + "revision + 1, data_revision = ?, evaluated_at = ?, schema_version = ?, "
            + "bundle_epoch = ?, verified_snapshot = NULL WHERE namespace = ?")) {
            publish.setString(1, snapshot.dataRevision());
            publish.setObject(2, OffsetDateTime.ofInstant(evaluated, java.time.ZoneOffset.UTC));
            publish.setLong(3, SCHEMA_VERSION);
            publish.setObject(4, OffsetDateTime.now(java.time.ZoneOffset.UTC));
            publish.setString(5, namespace);
            publish.executeUpdate();
        }
        return new IngestResult(readState(c, false), true);
    }

    /** Latest evidence instant across stored rows, or the epoch when none carries one. */
    private Instant evidenceClock(Connection c) throws SQLException {
        Instant latest = Instant.EPOCH;
        for (String collection : List.of("repositories", "campaigns", "workflows")) {
            CanonicalColumns.Table table = CanonicalColumns.table(collection);
            List<String> fields = new ArrayList<>();
            for (CanonicalColumns.Column column : table.columns()) {
                if ("timestamp".equals(column.kind()) && CLOCK_FIELDS.contains(column.field())) {
                    fields.add(column.name());
                }
            }
            if (fields.isEmpty()) {
                continue;
            }
            String expression = fields.size() == 1 ? fields.get(0)
                : "greatest(" + String.join(",", fields) + ")";
            try (PreparedStatement s = c.prepareStatement("SELECT max(" + expression + ") FROM "
                + table.table() + " WHERE namespace = ?")) {
                s.setString(1, namespace);
                try (ResultSet r = s.executeQuery()) {
                    r.next();
                    OffsetDateTime value = r.getObject(1, OffsetDateTime.class);
                    if (value != null && value.toInstant().isAfter(latest)) {
                        latest = value.toInstant();
                    }
                }
            }
        }
        return latest;
    }

    /** Never forwards driver messages: they can echo row values. */
    private static CanonicalException translate(Exception e) {
        if (e instanceof CanonicalException ce) {
            return ce;
        }
        if (e instanceof SQLException sql) {
            String state = sql.getSQLState();
            String reason = switch (state == null ? "" : state) {
                case "23503" -> "canonical record references a missing parent";
                case "23505" -> "duplicate canonical identity";
                case "23514", "23502" -> "canonical record violates a storage constraint";
                case "57014" -> "canonical ingestion timed out";
                default -> "canonical store failure";
            };
            return new CanonicalException(reason + " (SQLSTATE " + state + ")");
        }
        if (e instanceof IOException) {
            return new CanonicalException("snapshot shard unreadable", e);
        }
        return new CanonicalException("canonical ingestion failed", e);
    }

    /** Streams bound rows into bounded multi-row batches, one prepared statement per collection. */
    private final class RowWriter implements CanonicalSnapshot.RowSink, AutoCloseable {
        private final Connection connection;
        private final Map<String, PreparedStatement> statements = new LinkedHashMap<>();
        private final Map<String, Long> ordinals = new LinkedHashMap<>();
        private final Map<String, Integer> pending = new LinkedHashMap<>();

        RowWriter(Connection connection) {
            this.connection = connection;
        }

        @Override
        public void append(String collection, ObjectNode record) {
            CanonicalColumns.Table table = CanonicalColumns.table(collection);
            RowBinder.Bound row = RowBinder.bind(table, record);
            try {
                PreparedStatement s = statements.get(collection);
                if (s == null) {
                    s = connection.prepareStatement(insertSql(table));
                    statements.put(collection, s);
                }
                long ordinal = ordinals.merge(collection, 1L, Long::sum) - 1;
                s.setString(1, namespace);
                s.setLong(2, ordinal);
                s.setString(3, row.presentFields());
                for (int i = 0; i < row.values().length; i++) {
                    bindValue(s, 4 + i, row.values()[i]);
                }
                s.addBatch();
                if (pending.merge(collection, 1, Integer::sum) >= BATCH_ROWS) {
                    s.executeBatch();
                    pending.put(collection, 0);
                }
            } catch (SQLException e) {
                throw translate(e);
            }
        }

        void finish() throws SQLException {
            for (Map.Entry<String, PreparedStatement> e : statements.entrySet()) {
                if (pending.getOrDefault(e.getKey(), 0) > 0) {
                    e.getValue().executeBatch();
                }
            }
        }

        @Override
        public void close() throws SQLException {
            for (PreparedStatement s : statements.values()) {
                s.close();
            }
        }

        private static String insertSql(CanonicalColumns.Table table) {
            StringBuilder names = new StringBuilder("namespace, ordinal, present_fields");
            StringBuilder marks = new StringBuilder("?, ?, ?::bit varying");
            for (CanonicalColumns.Column column : table.columns()) {
                names.append(", ").append(column.name());
                marks.append(", ?");
            }
            return "INSERT INTO " + table.table() + " (" + names + ") VALUES (" + marks + ")";
        }

        private static void bindValue(PreparedStatement s, int index, Object value)
            throws SQLException {
            switch (value) {
                case null -> s.setNull(index, Types.NULL);
                case String text -> s.setString(index, text);
                case Boolean flag -> s.setBoolean(index, flag);
                case Long number -> s.setLong(index, number);
                case java.math.BigDecimal number -> s.setBigDecimal(index, number);
                case OffsetDateTime instant -> s.setObject(index, instant);
                default -> throw new CanonicalException("unsupported bound value");
            }
        }
    }
}
