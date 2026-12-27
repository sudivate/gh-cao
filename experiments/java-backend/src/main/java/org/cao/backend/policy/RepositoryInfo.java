package org.cao.backend.policy;

import java.util.regex.Pattern;

/**
 * Repository metadata evidence for inventory partitioning. Field order and names mirror the reference
 * inventory digest input; {@code pushedAt} and {@code defaultBranch} may be null.
 */
public record RepositoryInfo(
        long id,
        String fullName,
        boolean archived,
        boolean disabled,
        boolean isPrivate,
        String pushedAt,
        String defaultBranch) {
    private static final Pattern NAME = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");

    public RepositoryInfo {
        if (id <= 0 || fullName == null || !NAME.matcher(fullName).matches()) {
            throw new PolicyException("repository metadata is malformed");
        }
    }

    /** Compact JSON with the property order and escaping of JavaScript's {@code JSON.stringify}. */
    String canonicalJson() {
        return "{\"id\":" + id + ",\"full_name\":" + quote(fullName) + ",\"archived\":" + archived
                + ",\"disabled\":" + disabled + ",\"private\":" + isPrivate
                + ",\"pushed_at\":" + quote(pushedAt) + ",\"default_branch\":" + quote(defaultBranch) + "}";
    }

    private static String quote(String value) {
        if (value == null) {
            return "null";
        }
        StringBuilder out = new StringBuilder("\"");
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
                    boolean lone = Character.isSurrogate(c) && !(Character.isHighSurrogate(c)
                            && i + 1 < value.length() && Character.isLowSurrogate(value.charAt(i + 1)))
                            && !(Character.isLowSurrogate(c) && i > 0 && Character.isHighSurrogate(value.charAt(i - 1)));
                    if (c < 0x20 || lone) {
                        out.append(String.format("\\u%04x", (int) c));
                    } else {
                        out.append(c);
                    }
                }
            }
        }
        return out.append('"').toString();
    }
}
