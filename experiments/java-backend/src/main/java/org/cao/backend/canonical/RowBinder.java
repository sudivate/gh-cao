package org.cao.backend.canonical;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.math.BigDecimal;
import java.nio.charset.StandardCharsets;
import java.time.OffsetDateTime;
import java.time.format.DateTimeParseException;
import java.util.List;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Binds one canonical record to its typed relational columns, following the Go native writer
 * ({@code server/internal/postgresx/native.go}): fields absent from the registry are dropped, a
 * presence bit is kept per column, link values expand into relation/href/label children, and a
 * value of the wrong type fails the whole ingestion rather than being coerced.
 */
final class RowBinder {
    /** One bound row: the stored identity, the presence bits, and typed column values. */
    record Bound(String id, String presentFields, Object[] values) { }

    private static final Pattern INSTANT = Pattern.compile(
        "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}([.]\\d+)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$");
    private static final Pattern TARGET_COORDINATE =
        Pattern.compile("^([A-Za-z0-9][A-Za-z0-9-]*)/([A-Za-z0-9._-]+)$");
    private static final String CAMPAIGN_PREFIX = "campaign:dashboard-sources:";

    private RowBinder() { }

    static Bound bind(CanonicalColumns.Table table, ObjectNode input) {
        ObjectNode row = normalize(table.collection(), input);
        JsonNode idNode = row.get("id");
        if (idNode == null || !idNode.isTextual() || idNode.asText().isEmpty()) {
            throw new CanonicalException("native row requires a nonempty string id");
        }
        List<CanonicalColumns.Column> columns = table.columns();
        StringBuilder present = new StringBuilder(columns.size());
        Object[] values = new Object[columns.size()];
        for (int i = 0; i < columns.size(); i++) {
            CanonicalColumns.Column column = columns.get(i);
            JsonNode value = fieldValue(row, column.field());
            present.append(value != null ? '1' : '0');
            values[i] = value == null || value.isNull() ? null : convert(column, value);
        }
        return new Bound(idNode.asText(), present.toString(), values);
    }

    /** Mirrors {@code normalizeProjectedFacts} for the collections this backend stores. */
    private static ObjectNode normalize(String collection, ObjectNode input) {
        ObjectNode row = input;
        if ("repositories".equals(collection)) {
            JsonNode full = input.get("fullName");
            if (full != null && !full.isNull()) {
                Matcher parts = full.isTextual() ? TARGET_COORDINATE.matcher(full.asText()) : null;
                if (parts == null || !parts.matches()) {
                    throw new CanonicalException("fullName must be an owner/repository coordinate");
                }
                row = input.deepCopy();
                String[] fields = {"owner", "name"};
                for (int i = 0; i < fields.length; i++) {
                    String fact = parts.group(i + 1);
                    JsonNode existing = row.get(fields[i]);
                    if (existing != null && !(existing.isTextual() && existing.asText().equals(fact))) {
                        throw new CanonicalException(
                            fields[i] + " conflicts with recomputable fullName");
                    }
                    row.put(fields[i], fact);
                }
            }
        } else if ("workflows".equals(collection)) {
            JsonNode campaignId = input.get("campaignId");
            JsonNode campaign = input.get("campaign");
            boolean noId = campaignId == null || campaignId.isNull();
            boolean hasCampaign = campaign != null && !campaign.isNull()
                && !(campaign.isTextual() && campaign.asText().isEmpty());
            if (noId && hasCampaign) {
                if (!campaign.isTextual() || campaign.asText().isBlank()) {
                    throw new CanonicalException("workflow.campaign must be a nonempty slug");
                }
                row = input.deepCopy();
                row.put("campaignId", CAMPAIGN_PREFIX + encodeCoordinate(campaign.asText().strip()));
            }
        }
        return row;
    }

    /** Resolves a registry field, expanding {@code xLink.relation|href|label} for link values. */
    private static JsonNode fieldValue(ObjectNode row, String path) {
        int dot = path.indexOf('.');
        if (dot < 0) {
            return row.get(path);
        }
        String field = path.substring(0, dot);
        String child = path.substring(dot + 1);
        JsonNode value = row.get(field);
        if (value == null || value.isNull()) {
            return null;
        }
        if (value.isTextual() && (field.endsWith("Link") || field.endsWith("-link"))) {
            String relation = field.endsWith("Link")
                ? field.substring(0, field.length() - 4) : field.substring(0, field.length() - 5);
            return switch (child) {
                case "href" -> value;
                case "relation" -> com.fasterxml.jackson.databind.node.TextNode.valueOf(relation);
                case "label" -> com.fasterxml.jackson.databind.node.TextNode
                    .valueOf(linkLabel(relation, value.asText()));
                default -> null;
            };
        }
        return value.isObject() ? value.get(child) : null;
    }

    private static String linkLabel(String relation, String href) {
        if ("run".equals(relation)) {
            int slash = href.lastIndexOf('/');
            if (slash >= 0 && slash < href.length() - 1) {
                return "View run " + href.substring(slash + 1);
            }
        }
        return "View " + relation;
    }

    private static Object convert(CanonicalColumns.Column column, JsonNode value) {
        switch (column.kind()) {
            case "object" -> {
                if (value.isObject() || value.isTextual()) {
                    return Boolean.TRUE;
                }
            }
            case "boolean" -> {
                if (value.isBoolean()) {
                    return value.booleanValue();
                }
            }
            case "numeric" -> {
                if (value.isNumber()) {
                    return number(column, value);
                }
            }
            case "timestamp" -> {
                if (value.isTextual()) {
                    return instant(value.asText());
                }
            }
            default -> {
                if (value.isTextual()) {
                    return value.asText();
                }
            }
        }
        throw new CanonicalException("invalid native field type for " + column.field());
    }

    private static Object number(CanonicalColumns.Column column, JsonNode value) {
        if ("BIGINT".equals(column.sql())) {
            if (!value.isIntegralNumber() || !value.canConvertToLong()) {
                throw new CanonicalException("expected a native integer for " + column.field());
            }
            return value.longValue();
        }
        return new BigDecimal(value.decimalValue().toString());
    }

    private static OffsetDateTime instant(String text) {
        if (!INSTANT.matcher(text).matches()) {
            throw new CanonicalException("invalid canonical timestamp");
        }
        try {
            return OffsetDateTime.parse(text);
        } catch (DateTimeParseException e) {
            throw new CanonicalException("invalid canonical timestamp");
        }
    }

    /** Stable coordinate escaping shared with {@code model.EncodeCoordinate}. */
    static String encodeCoordinate(String value) {
        StringBuilder out = new StringBuilder();
        for (byte b : value.getBytes(StandardCharsets.UTF_8)) {
            int c = b & 0xff;
            if (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
                || "-_.!~*'()".indexOf(c) >= 0) {
                out.append((char) c);
            } else {
                out.append('%').append("0123456789ABCDEF".charAt(c >> 4))
                    .append("0123456789ABCDEF".charAt(c & 15));
            }
        }
        return out.toString();
    }
}
