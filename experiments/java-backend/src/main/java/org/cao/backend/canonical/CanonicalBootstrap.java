package org.cao.backend.canonical;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.PreparedStatement;
import java.sql.SQLException;
import java.sql.Statement;
import org.cao.backend.operational.PostgresEndpoint;

/**
 * Explicit schema-owner operation that creates the canonical tables for the collections this
 * backend stores. Runtime processes never call it: {@link PostgresCanonicalStore#open} only
 * verifies that provisioned storage exists.
 */
public final class CanonicalBootstrap {
    private static final int LOCK_A = 712083241;
    private static final int LOCK_B = 17484;

    private CanonicalBootstrap() { }

    public static void provision(PostgresEndpoint endpoint) {
        String ddl = loadSchema();
        try (Connection c = DriverManager.getConnection(endpoint.jdbcUrl(),
            endpoint.connectionProperties())) {
            c.setAutoCommit(false);
            // Exclusive maintenance lock; ingestion holds the shared form of the same key.
            try (PreparedStatement lock = c.prepareStatement("SELECT pg_advisory_xact_lock(?, ?)")) {
                lock.setInt(1, LOCK_A);
                lock.setInt(2, LOCK_B);
                lock.execute();
            }
            try (Statement s = c.createStatement()) {
                s.execute(ddl);
            }
            c.commit();
        } catch (SQLException e) {
            throw new CanonicalException("canonical bootstrap failed (SQLSTATE " + e.getSQLState() + ")");
        }
    }

    private static String loadSchema() {
        try (InputStream in = CanonicalBootstrap.class.getResourceAsStream("schema.sql")) {
            if (in == null) {
                throw new CanonicalException("canonical schema resource is missing");
            }
            return new String(in.readAllBytes(), StandardCharsets.UTF_8);
        } catch (IOException e) {
            throw new CanonicalException("canonical schema resource unreadable", e);
        }
    }
}
