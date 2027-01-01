package org.cao.backend.inventory;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.JsonNodeFactory;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.util.regex.Pattern;
import org.cao.backend.policy.PolicyException;

/**
 * Repository metadata evidence for one inventory entry, validated like the reference {@code loadRepository}:
 * positive safe-integer id, {@code owner/name} identity and strict Booleans. Nothing here is fetched; the
 * caller supplies evidence it obtained through its own adapter.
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
    private static final long MAX_SAFE_INTEGER = 9_007_199_254_740_991L;

    public RepositoryRecord {
        if (id <= 0 || id > MAX_SAFE_INTEGER) {
            throw new PolicyException("repository id must be a positive safe integer");
        }
        if (fullName == null || !REPOSITORY.matcher(fullName).matches()) {
            throw new PolicyException("repository metadata does not use owner/repository form");
        }
    }

    public static RepositoryRecord fromJson(JsonNode node) {
        if (node == null || !node.isObject()) {
            throw new PolicyException("repository metadata must be an object");
        }
        JsonNode id = node.get("id");
        if (id == null || !id.isIntegralNumber() || !id.canConvertToLong()) {
            throw new PolicyException("repository id must be an integer");
        }
        return new RepositoryRecord(id.asLong(), text(node, "full_name", false),
                bool(node, "archived"), bool(node, "disabled"), bool(node, "private"),
                text(node, "pushed_at", true), text(node, "default_branch", true));
    }

    /** Field order matches the reference object so the serialized form is stable. */
    public ObjectNode toNode() {
        ObjectNode node = JsonNodeFactory.instance.objectNode();
        node.put("id", id);
        node.put("full_name", fullName);
        node.put("archived", archived);
        node.put("disabled", disabled);
        node.put("private", isPrivate);
        node.put("pushed_at", pushedAt);
        node.put("default_branch", defaultBranch);
        return node;
    }

    /** Equivalent of {@code JSON.stringify} over the reference object. */
    String canonicalJson() {
        StringBuilder out = new StringBuilder("{\"id\":").append(id).append(",\"full_name\":");
        JsJson.quote(out, fullName);
        out.append(",\"archived\":").append(archived)
                .append(",\"disabled\":").append(disabled)
                .append(",\"private\":").append(isPrivate)
                .append(",\"pushed_at\":");
        nullable(out, pushedAt);
        out.append(",\"default_branch\":");
        nullable(out, defaultBranch);
        return out.append('}').toString();
    }

    private static void nullable(StringBuilder out, String value) {
        if (value == null) {
            out.append("null");
        } else {
            JsJson.quote(out, value);
        }
    }

    private static boolean bool(JsonNode node, String key) {
        JsonNode value = node.get(key);
        if (value == null || !value.isBoolean()) {
            throw new PolicyException("repository " + key + " must be a Boolean");
        }
        return value.asBoolean();
    }

    private static String text(JsonNode node, String key, boolean optional) {
        JsonNode value = node.get(key);
        if (value == null || value.isNull()) {
            if (optional) {
                return null;
            }
            throw new PolicyException("repository " + key + " is required");
        }
        if (!value.isTextual()) {
            throw new PolicyException("repository " + key + " must be a string");
        }
        return value.asText();
    }
}
