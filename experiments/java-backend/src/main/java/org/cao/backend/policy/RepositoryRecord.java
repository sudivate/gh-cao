package org.cao.backend.policy;

import java.util.regex.Pattern;

/**
 * Verified repository metadata used for inventory partitioning. Its canonical JSON form is the input
 * of the inventory version digest and matches the key order and escaping of JavaScript
 * {@code JSON.stringify} so that equal inventories produce equal versions across implementations.
 */
public record RepositoryRecord(
        long id,
        String fullName,
        boolean archived,
        boolean disabled,
        boolean isPrivate,
        String pushedAt,
        String defaultBranch) {
    private static final Pattern REPOSITORY = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");

    public RepositoryRecord {
        if (id <= 0 || fullName == null || !REPOSITORY.matcher(fullName).matches()) {
            throw new PolicyException("repository metadata is malformed");
        }
    }

    String canonicalJson() {
        StringBuilder out = new StringBuilder(160);
        out.append("{\"id\":").append(id).append(",\"full_name\":");
        quote(out, fullName);
        out.append(",\"archived\":").append(archived).append(",\"disabled\":").append(disabled);
        out.append(",\"private\":").append(isPrivate).append(",\"pushed_at\":");
        quoteOrNull(out, pushedAt);
        out.append(",\"default_branch\":");
        quoteOrNull(out, defaultBranch);
        return out.append('}').toString();
    }

    private static void quoteOrNull(StringBuilder out, String value) {
        if (value == null) {
            out.append("null");
        } else {
            quote(out, value);
        }
    }

    private static void quote(StringBuilder out, String value) {
        out.append('"');
        for (int i = 0; i < value.length(); i++) {
            char c = value.charAt(i);
            switch (c) {
                case '"' -> out.append("\\\"");
                case '\\' -> out.append("\\\\");
                case '\b' -> out.append("\\b");
                case '\f' -> out.append("\\f");
                case '\n' -> out.append("\\n");
                case '\r' -> out.append("\\r");
                case '\t' -> out.append("\\t");
                default -> {
                    boolean loneSurrogate = Character.isHighSurrogate(c)
                            ? i + 1 >= value.length() || !Character.isLowSurrogate(value.charAt(i + 1))
                            : Character.isLowSurrogate(c) && (i == 0 || !Character.isHighSurrogate(value.charAt(i - 1)));
                    if (c < 0x20 || loneSurrogate) {
                        out.append(String.format("\\u%04x", (int) c));
                    } else {
                        out.append(c);
                    }
                }
            }
        }
        out.append('"');
    }
}
