package org.cao.backend.inventory;

/** Reproduces ECMAScript {@code JSON.stringify} bytes for the fixed repository record. */
final class JsJson {
    private JsJson() { }

    static String repository(RepositoryMetadata r) {
        StringBuilder out = new StringBuilder("{\"id\":").append(r.id());
        out.append(",\"full_name\":");
        string(out, r.fullName());
        out.append(",\"archived\":").append(r.archived());
        out.append(",\"disabled\":").append(r.disabled());
        out.append(",\"private\":").append(r.isPrivate());
        out.append(",\"pushed_at\":");
        nullable(out, r.pushedAt());
        out.append(",\"default_branch\":");
        nullable(out, r.defaultBranch());
        return out.append('}').toString();
    }

    private static void nullable(StringBuilder out, String value) {
        if (value == null) {
            out.append("null");
        } else {
            string(out, value);
        }
    }

    private static void string(StringBuilder out, String value) {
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
                    boolean highPair = Character.isHighSurrogate(c) && i + 1 < value.length()
                            && Character.isLowSurrogate(value.charAt(i + 1));
                    if (highPair) {
                        out.append(c).append(value.charAt(++i));
                    } else if (c < 0x20 || Character.isSurrogate(c)) {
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
