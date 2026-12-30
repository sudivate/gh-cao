package org.cao.backend.canonical;

import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.time.Instant;
import java.time.OffsetDateTime;
import java.time.ZoneOffset;
import java.util.LinkedHashMap;
import java.util.Map;
import java.util.Optional;
import org.cao.backend.operational.PostgresEndpoint;

/**
 * PostgreSQL adapter for {@link CanonicalStorage}. It opens pre-provisioned state only (never runs
 * DDL). Publication holds the namespace state row lock for the whole transaction, replaces every
 * collection and advances the revision in one commit, so a reader in a repeatable-read transaction
 * sees either the previous or the new dataset, and any failure leaves the previous one active.
 */
public final class PostgresCanonicalStore implements CanonicalStorage {
    private static final int READ_TIMEOUT_SECONDS = 5;
    private static final int WRITE_TIMEOUT_SECONDS = 120;
    private static final int BATCH_ROWS = 512;

    private final PostgresEndpoint endpoint;
    private final String namespace;

    private PostgresCanonicalStore(PostgresEndpoint endpoint, String namespace) {
        this.endpoint = endpoint;
        this.namespace = namespace;
    }

    static String requireNamespace(String namespace) {
        if (namespace == null || namespace.isBlank() || namespace.length() > 1024
            || namespace.indexOf('\0') >= 0) {
            throw new CanonicalStoreException("empty, oversized, or NUL-containing namespace");
        }
        return namespace;
    }

    /** Opens an existing, provisioned namespace; unprovisioned storage fails closed. */
    public static PostgresCanonicalStore open(PostgresEndpoint endpoint, String namespace) {
        PostgresCanonicalStore store = new PostgresCanonicalStore(endpoint, requireNamespace(namespace));
        store.state();
        return store;
    }

    public String namespace() {
        return namespace;
    }

    @Override
    public CanonicalState state() {
        try (Connection c = endpoint.connect()) {
            c.setReadOnly(true);
            c.setAutoCommit(false);
            c.setTransactionIsolation(Connection.TRANSACTION_REPEATABLE_READ);
            CanonicalState state = readState(c);
            c.commit();
            return state;
        } catch (SQLException e) {
            throw unavailable(e);
        }
    }

    private CanonicalState readState(Connection c) throws SQLException {
        long revision;
        String dataRevision;
        Instant evaluated;
        try (PreparedStatement s = c.prepareStatement("SELECT layout, revision, data_revision, "
            + "evaluated_at FROM cao_canonical_state WHERE namespace = ?")) {
            s.setString(1, namespace);
            s.setQueryTimeout(READ_TIMEOUT_SECONDS);
            try (ResultSet r = s.executeQuery()) {
                if (!r.next()) {
                    throw new CanonicalStoreException("canonical namespace is not provisioned");
                }
                if (r.getInt(1) != 1) {
                    throw new CanonicalStoreException(
                        "canonical layout requires an owner-run rebuild; no conversion is attempted");
                }
                revision = r.getLong(2);
                dataRevision = r.getString(3);
                OffsetDateTime at = r.getObject(4, OffsetDateTime.class);
                evaluated = at == null ? null : at.toInstant();
            }
        }
        if (revision == 0 || dataRevision.isEmpty()) {
            return CanonicalState.empty();
        }
        Map<String, Long> counts = new LinkedHashMap<>();
        for (CanonicalCollection collection : CanonicalCollection.values()) {
            try (PreparedStatement s = c.prepareStatement("SELECT count(*) FROM " + collection.table()
                + " WHERE namespace = ?")) {
                s.setString(1, namespace);
                s.setQueryTimeout(READ_TIMEOUT_SECONDS);
                try (ResultSet r = s.executeQuery()) {
                    r.next();
                    counts.put(collection.collection(), r.getLong(1));
                }
            }
        }
        return new CanonicalState(true, revision, dataRevision, Optional.ofNullable(evaluated),
            Map.copyOf(counts));
    }

    @Override
    public CanonicalState publish(CanonicalSnapshot snapshot, boolean force) {
        try (Connection c = endpoint.connect()) {
            c.setAutoCommit(false);
            try (PreparedStatement bound = c.prepareStatement(
                "SELECT set_config('lock_timeout', ?, true), set_config('statement_timeout', ?, true)")) {
                String millis = Integer.toString(WRITE_TIMEOUT_SECONDS * 1000);
                bound.setString(1, millis);
                bound.setString(2, millis);
                bound.execute();
            }
            String active = lockNamespace(c);
            if (!force && snapshot.dataRevision().equals(active)) {
                c.rollback();
                return state();
            }
            Instant evaluated = replace(c, snapshot);
            long revision = advance(c, snapshot.dataRevision(), evaluated);
            c.commit();
            return state(revision);
        } catch (SQLException e) {
            throw unavailable(e);
        }
    }

    /** Serializes writers on the state row and returns the active data revision. */
    private String lockNamespace(Connection c) throws SQLException {
        try (PreparedStatement s = c.prepareStatement("SELECT layout, data_revision FROM "
            + "cao_canonical_state WHERE namespace = ? FOR UPDATE")) {
            s.setString(1, namespace);
            try (ResultSet r = s.executeQuery()) {
                if (!r.next()) {
                    throw new CanonicalStoreException("canonical namespace is not provisioned");
                }
                if (r.getInt(1) != 1) {
                    throw new CanonicalStoreException(
                        "canonical layout requires an owner-run rebuild; no conversion is attempted");
                }
                return r.getString(2);
            }
        }
    }

    /** Deletes the namespace's rows and inserts the snapshot; returns the newest source timestamp. */
    private Instant replace(Connection c, CanonicalSnapshot snapshot) throws SQLException {
        for (CanonicalCollection collection : new CanonicalCollection[] {
            CanonicalCollection.RUNS, CanonicalCollection.WORKFLOWS, CanonicalCollection.REPOSITORIES}) {
            try (PreparedStatement s = c.prepareStatement("DELETE FROM " + collection.table()
                + " WHERE namespace = ?")) {
                s.setString(1, namespace);
                s.executeUpdate();
            }
        }
        OffsetDateTime ingestedAt = OffsetDateTime.now(ZoneOffset.UTC);
        Instant newest = null;
        Map<CanonicalCollection, Long> ordinals = new LinkedHashMap<>();
        Map<CanonicalCollection, PreparedStatement> inserts = new LinkedHashMap<>();
        Map<CanonicalCollection, Integer> pending = new LinkedHashMap<>();
        try {
            for (CanonicalSnapshot.Row row : snapshot.rows()) {
                CanonicalCollection collection = row.collection();
                PreparedStatement insert = inserts.get(collection);
                if (insert == null) {
                    insert = c.prepareStatement(insertSql(collection));
                    inserts.put(collection, insert);
                }
                long ordinal = ordinals.merge(collection, 1L, Long::sum) - 1;
                bind(insert, collection, row.bound(), ordinal, ingestedAt);
                insert.addBatch();
                if (pending.merge(collection, 1, Integer::sum) >= BATCH_ROWS) {
                    insert.executeBatch();
                    pending.put(collection, 0);
                }
                for (Object value : row.bound().values()) {
                    if (value instanceof OffsetDateTime at
                        && (newest == null || at.toInstant().isAfter(newest))) {
                        newest = at.toInstant();
                    }
                }
            }
            for (PreparedStatement insert : inserts.values()) {
                insert.executeBatch();
            }
        } finally {
            for (PreparedStatement insert : inserts.values()) {
                insert.close();
            }
        }
        return newest;
    }

    private static String insertSql(CanonicalCollection collection) {
        StringBuilder names = new StringBuilder("namespace, ordinal, present_fields");
        StringBuilder marks = new StringBuilder("?, ?, ?::bit varying");
        for (CanonicalCollection.Column column : collection.columns()) {
            names.append(", ").append(column.sql());
            marks.append(", ?");
        }
        if (collection.derivesRunAt()) {
            names.append(", run_at");
            marks.append(", ?");
        }
        return "INSERT INTO " + collection.table() + " (" + names + ") VALUES (" + marks + ")";
    }

    private void bind(PreparedStatement s, CanonicalCollection collection,
                      CanonicalCollection.Bound bound, long ordinal, OffsetDateTime ingestedAt)
        throws SQLException {
        s.setString(1, namespace);
        s.setLong(2, ordinal);
        s.setString(3, bound.presentFields());
        Object[] values = collection.derivesRunAt() ? collection.withRunAt(bound, ingestedAt)
            : bound.values();
        for (int i = 0; i < values.length; i++) {
            int index = 4 + i;
            Object value = values[i];
            if (value == null) {
                s.setNull(index, i < collection.columns().size()
                    ? collection.columns().get(i).kind().sqlType() : java.sql.Types.TIMESTAMP_WITH_TIMEZONE);
            } else {
                s.setObject(index, value);
            }
        }
    }

    private long advance(Connection c, String dataRevision, Instant evaluated) throws SQLException {
        try (PreparedStatement s = c.prepareStatement("UPDATE cao_canonical_state SET "
            + "revision = revision + 1, data_revision = ?, evaluated_at = ?, schema_version = ? "
            + "WHERE namespace = ? RETURNING revision")) {
            s.setString(1, dataRevision);
            s.setObject(2, evaluated == null ? null : OffsetDateTime.ofInstant(evaluated, ZoneOffset.UTC),
                java.sql.Types.TIMESTAMP_WITH_TIMEZONE);
            s.setLong(3, CanonicalSnapshot.SCHEMA_VERSION);
            s.setString(4, namespace);
            try (ResultSet r = s.executeQuery()) {
                r.next();
                return r.getLong(1);
            }
        }
    }

    private CanonicalState state(long expectedRevision) {
        CanonicalState state = state();
        if (state.revision() < expectedRevision) {
            throw new CanonicalStoreException("published canonical revision is not visible");
        }
        return state;
    }

    /** Never leaks driver messages, which can echo connection details, to callers. */
    private static CanonicalStoreException unavailable(SQLException e) {
        String code = e.getSQLState() == null ? "unknown" : e.getSQLState();
        if ("23503".equals(code)) {
            return new CanonicalStoreException(
                "canonical relationships are broken; the previous dataset stays active (SQLSTATE 23503)");
        }
        if ("23505".equals(code)) {
            return new CanonicalStoreException(
                "duplicate canonical identity in snapshot; the previous dataset stays active (SQLSTATE 23505)");
        }
        return new CanonicalStoreException("canonical store unavailable (SQLSTATE " + code + ")");
    }
}
