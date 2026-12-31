package org.cao.backend.canonical;

import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.regex.Pattern;

/**
 * Typed column registry for the canonical collections this backend stores, read from
 * {@code columns.tsv} (a read-only extract of the generated {@code schema.gen.go} registry at the
 * recorded source SHA). It is the only source of column names, so SQL identifiers are never
 * derived from snapshot input.
 */
final class CanonicalColumns {
    /** Canonical collections registered by {@code server/spec/storage.tsp} (canonical = true). */
    static final Set<String> REGISTERED = Set.of("repositories", "campaigns", "workflows", "runs",
        "audits", "domains", "evals", "experiments", "evalObservations", "experimentAssignments",
        "friction", "graders", "graderObservations", "issues", "operationalValueEvidence",
        "operationalValues", "outputLifecycles", "skills", "tools", "workflowValueCollections");

    /** Collections the Run shard phase carries; all others belong to the record phase. */
    static final Set<String> RUN_PHASE = Set.of("campaigns", "repositories", "workflows", "runs",
        "experiments", "experimentAssignments");

    private static final Pattern IDENTIFIER = Pattern.compile("[a-z][a-z0-9_]*");
    private static final Map<String, Table> TABLES = load();

    record Column(String field, String name, String kind, String sql) { }

    record Table(String collection, String table, List<Column> columns) { }

    private CanonicalColumns() { }

    /** Returns the table for a collection this backend implements, or null. */
    static Table table(String collection) {
        return TABLES.get(collection);
    }

    static boolean implemented(String collection) {
        return TABLES.containsKey(collection);
    }

    static Set<String> implementedCollections() {
        return TABLES.keySet();
    }

    private static Map<String, Table> load() {
        try (InputStream in = CanonicalColumns.class.getResourceAsStream("columns.tsv")) {
            if (in == null) {
                throw new CanonicalException("canonical column registry resource is missing");
            }
            Map<String, List<Column>> columns = new LinkedHashMap<>();
            Map<String, String> tables = new LinkedHashMap<>();
            BufferedReader reader = new BufferedReader(new InputStreamReader(in, StandardCharsets.UTF_8));
            String line;
            while ((line = reader.readLine()) != null) {
                if (line.isBlank()) {
                    continue;
                }
                String[] f = line.split("\t", -1);
                if (f.length != 6 || !IDENTIFIER.matcher(f[1]).matches()
                    || !IDENTIFIER.matcher(f[3]).matches()) {
                    throw new CanonicalException("canonical column registry is malformed");
                }
                tables.put(f[0], f[1]);
                columns.computeIfAbsent(f[0], k -> new ArrayList<>())
                    .add(new Column(f[2], f[3], f[4], f[5]));
            }
            Map<String, Table> result = new LinkedHashMap<>();
            for (Map.Entry<String, List<Column>> e : columns.entrySet()) {
                result.put(e.getKey(), new Table(e.getKey(), tables.get(e.getKey()),
                    List.copyOf(e.getValue())));
            }
            return Map.copyOf(result);
        } catch (IOException e) {
            throw new CanonicalException("canonical column registry unreadable", e);
        }
    }
}
