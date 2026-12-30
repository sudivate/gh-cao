package org.cao.backend.canonical;

import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.regex.Pattern;
import org.cao.backend.operational.PostgresEndpoint;

/**
 * Explicit schema-owner operations for canonical storage. Runtime processes never call them: they
 * open pre-provisioned state only, so a runtime login needs no DDL privilege.
 */
public final class CanonicalBootstrap {
    private static final int LOCK_A = 712083241;
    private static final int LOCK_B = 17486;
    private static final Pattern ROLE = Pattern.compile("[a-z_][a-z0-9_]{0,62}");

    private CanonicalBootstrap() { }

    /** Creates the canonical tables (idempotent) and registers the namespace with no published data. */
    public static void provision(PostgresEndpoint endpoint, String namespace) {
        PostgresCanonicalStore.requireNamespace(namespace);
        String ddl = resource("schema.sql");
        try (Connection c = endpoint.connect()) {
            c.setAutoCommit(false);
            lock(c);
            try (Statement s = c.createStatement()) {
                s.execute(ddl);
            }
            try (PreparedStatement insert = c.prepareStatement(
                "INSERT INTO cao_canonical_state(namespace) VALUES (?) ON CONFLICT DO NOTHING")) {
                insert.setString(1, namespace);
                insert.executeUpdate();
            }
            c.commit();
        } catch (SQLException e) {
            throw new CanonicalStoreException("canonical bootstrap failed (SQLSTATE " + e.getSQLState() + ")");
        }
    }

    /** Grants the reviewed runtime privileges to an existing non-owner role; the name is validated. */
    public static void grantRuntime(PostgresEndpoint endpoint, String role) {
        if (role == null || !ROLE.matcher(role).matches()) {
            throw new CanonicalStoreException("runtime role must be a lowercase PostgreSQL identifier");
        }
        String grants = resource("runtime-grants.sql").replace("{{role}}", "\"" + role + "\"");
        try (Connection c = endpoint.connect(); Statement s = c.createStatement()) {
            s.execute(grants);
        } catch (SQLException e) {
            throw new CanonicalStoreException("canonical grant failed (SQLSTATE " + e.getSQLState() + ")");
        }
    }

    private static void lock(Connection c) throws SQLException {
        try (PreparedStatement lock = c.prepareStatement("SELECT pg_advisory_xact_lock(?, ?)")) {
            lock.setInt(1, LOCK_A);
            lock.setInt(2, LOCK_B);
            lock.execute();
        }
    }

    private static String resource(String name) {
        try (InputStream in = CanonicalBootstrap.class.getResourceAsStream(name)) {
            if (in == null) {
                throw new CanonicalStoreException("canonical resource is missing: " + name);
            }
            return new String(in.readAllBytes(), StandardCharsets.UTF_8);
        } catch (IOException e) {
            throw new CanonicalStoreException("canonical resource unreadable: " + name, e);
        }
    }
}
