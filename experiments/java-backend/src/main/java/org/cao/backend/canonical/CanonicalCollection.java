package org.cao.backend.canonical;

import java.sql.Types;
import java.time.DateTimeException;
import java.time.OffsetDateTime;
import java.util.List;
import java.util.regex.Pattern;

import com.fasterxml.jackson.databind.JsonNode;

/**
 * The canonical collections this backend stores, with their native SQL column mapping
 * (specs/dashboard-data.md sections 7-9; field names match {@code server/spec/storage.tsp}). Only a
 * subset of each entity is stored; fields outside the listed columns are not persisted, as the
 * Go server also keeps only fields declared in its registry. Every value is a native scalar.
 */
public enum CanonicalCollection {
    REPOSITORIES("repositories", "cao_canonical_repositories", false, List.of(
        new Column("id", "id", Kind.TEXT, true),
        new Column("name", "name", Kind.TEXT),
        new Column("observedAt", "observed_at", Kind.TIMESTAMP),
        new Column("owner", "owner", Kind.TEXT),
        new Column("rolloutMode", "rollout_mode", Kind.TEXT),
        new Column("lifecycle", "lifecycle", Kind.TEXT),
        new Column("visibility", "visibility", Kind.TEXT))),
    WORKFLOWS("workflows", "cao_canonical_workflows", false, List.of(
        new Column("id", "id", Kind.TEXT, true),
        new Column("name", "name", Kind.TEXT),
        new Column("path", "path", Kind.TEXT),
        new Column("state", "state", Kind.TEXT),
        new Column("createdAt", "created_at", Kind.TIMESTAMP),
        new Column("observedAt", "observed_at", Kind.TIMESTAMP),
        new Column("updatedAt", "updated_at", Kind.TIMESTAMP),
        new Column("repositoryId", "repository_id", Kind.TEXT, true),
        new Column("sourceKind", "source_kind", Kind.TEXT))),
    RUNS("runs", "cao_canonical_runs", true, List.of(
        new Column("id", "id", Kind.TEXT, true),
        new Column("repositoryId", "repository_id", Kind.TEXT, true),
        new Column("workflowId", "workflow_id", Kind.TEXT, true),
        new Column("githubRunId", "github_run_id", Kind.TEXT),
        new Column("attempt", "attempt", Kind.BIGINT),
        new Column("event", "event", Kind.TEXT),
        new Column("status", "status", Kind.TEXT),
        new Column("conclusion", "conclusion", Kind.TEXT),
        new Column("createdAt", "created_at", Kind.TIMESTAMP),
        new Column("startedAt", "started_at", Kind.TIMESTAMP),
        new Column("completedAt", "completed_at", Kind.TIMESTAMP),
        new Column("updatedAt", "updated_at", Kind.TIMESTAMP),
        new Column("headSha", "head_sha", Kind.TEXT),
        new Column("modelId", "model_id", Kind.TEXT)));

    /** Maximum UTF-8 size of one text value (a Java-backend bound, not a Go contract). */
    static final int MAX_TEXT_BYTES = 65536;
    private static final Pattern INSTANT = Pattern.compile(
        "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}([.]\\d{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$");
    private static final String RUN_PREFIX = "github:run:";

    /** Storage type of one column. */
    public enum Kind {
        TEXT(Types.VARCHAR), TIMESTAMP(Types.TIMESTAMP_WITH_TIMEZONE), BIGINT(Types.BIGINT);

        private final int sqlType;

        Kind(int sqlType) {
            this.sqlType = sqlType;
        }

        int sqlType() {
            return sqlType;
        }
    }

    /** One persisted field: canonical JSON name, SQL column and type. */
    public record Column(String field, String sql, Kind kind, boolean required) {
        Column(String field, String sql, Kind kind) {
            this(field, sql, kind, false);
        }
    }

    /** A validated row: present-field bitmap and native values aligned with {@link #columns()}. */
    public record Bound(String id, String presentFields, Object[] values) { }

    private final String collection;
    private final String table;
    private final boolean derivesRunAt;
    private final List<Column> columns;

    CanonicalCollection(String collection, String table, boolean derivesRunAt, List<Column> columns) {
        this.collection = collection;
        this.table = table;
        this.derivesRunAt = derivesRunAt;
        this.columns = columns;
    }

    public String collection() {
        return collection;
    }

    public String table() {
        return table;
    }

    public List<Column> columns() {
        return columns;
    }

    boolean derivesRunAt() {
        return derivesRunAt;
    }

    /** Resolves a shard collection name; anything else is explicitly unsupported, never skipped. */
    public static CanonicalCollection of(String name) {
        for (CanonicalCollection c : values()) {
            if (c.collection.equals(name)) {
                return c;
            }
        }
        throw new CanonicalInputException("canonical collection is not supported by the Java backend yet: "
            + (name == null ? "<missing>" : name.length() > 64 ? name.substring(0, 64) : name));
    }

    /**
     * Validates a record against the section 7-9 contract subset. Absent fields stay distinct from
     * explicit nulls through the bitmap; a present value of the wrong type is rejected, never coerced.
     */
    public Bound bind(JsonNode record) {
        if (record == null || !record.isObject()) {
            throw new CanonicalInputException(collection + " record must be an object");
        }
        Object[] values = new Object[columns.size()];
        StringBuilder present = new StringBuilder(columns.size());
        for (int i = 0; i < columns.size(); i++) {
            Column column = columns.get(i);
            JsonNode node = record.get(column.field());
            present.append(node == null ? '0' : '1');
            values[i] = node == null || node.isNull() ? null : convert(column, node);
        }
        for (int i = 0; i < columns.size(); i++) {
            if (columns.get(i).required() && (values[i] == null || ((String) values[i]).isEmpty())) {
                throw new CanonicalInputException(collection + " record requires a nonempty "
                    + columns.get(i).field());
            }
        }
        String id = (String) values[0];
        if (this == RUNS) {
            checkRun(id, values);
        }
        return new Bound(id, present.toString(), values);
    }

    /** RUN-002: a repository-scoped canonical identity must end in its GitHub run ID; attempts never differ it. */
    private static void checkRun(String id, Object[] values) {
        String githubRunId = (String) values[3];
        if (id.startsWith(RUN_PREFIX) && githubRunId != null && !id.endsWith(":" + githubRunId)) {
            throw new CanonicalInputException("runs record id does not match its githubRunId");
        }
        Object attempt = values[4];
        if (attempt != null && (Long) attempt < 1) {
            throw new CanonicalInputException("runs.attempt must be a positive integer");
        }
    }

    /** First non-null timestamp in Go's order selects the Run's day bucket; absent evidence uses ingestion time. */
    Object[] withRunAt(Bound bound, OffsetDateTime ingestedAt) {
        Object[] out = new Object[bound.values().length + 1];
        System.arraycopy(bound.values(), 0, out, 0, bound.values().length);
        Object runAt = ingestedAt;
        for (int index : new int[] {8, 9, 10, 11}) {
            if (bound.values()[index] != null) {
                runAt = bound.values()[index];
                break;
            }
        }
        out[out.length - 1] = runAt;
        return out;
    }

    private Object convert(Column column, JsonNode node) {
        String where = collection + "." + column.field();
        switch (column.kind()) {
            case TEXT:
                if (!node.isTextual()) {
                    throw new CanonicalInputException(where + " must be a string");
                }
                return text(where, node.textValue());
            case TIMESTAMP:
                if (!node.isTextual() || !INSTANT.matcher(node.textValue()).matches()) {
                    throw new CanonicalInputException(where + " must be an RFC 3339 timestamp");
                }
                try {
                    return OffsetDateTime.parse(node.textValue());
                } catch (DateTimeException e) {
                    throw new CanonicalInputException(where + " is not a valid timestamp");
                }
            case BIGINT:
                if (!node.isIntegralNumber() || !node.canConvertToLong()) {
                    throw new CanonicalInputException(where + " must be an integer");
                }
                return node.longValue();
            default:
                throw new IllegalStateException("unknown column kind");
        }
    }

    private static String text(String where, String value) {
        if (value.indexOf('\0') >= 0) {
            throw new CanonicalInputException(where + " contains NUL");
        }
        int bytes = 0;
        for (int i = 0; i < value.length(); i++) {
            char c = value.charAt(i);
            if (Character.isHighSurrogate(c) && i + 1 < value.length()
                && Character.isLowSurrogate(value.charAt(i + 1))) {
                i++;
                bytes += 4;
            } else if (Character.isSurrogate(c)) {
                throw new CanonicalInputException(where + " contains an unpaired surrogate");
            } else {
                bytes += c < 0x80 ? 1 : c < 0x800 ? 2 : 3;
            }
            if (bytes > MAX_TEXT_BYTES) {
                throw new CanonicalInputException(where + " exceeds " + MAX_TEXT_BYTES + " bytes");
            }
        }
        return value;
    }
}
