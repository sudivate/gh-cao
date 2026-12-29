package org.cao.backend.inventory;

import java.util.regex.Pattern;

/**
 * Repository evidence used for inventory partitioning. The field set and order match what the
 * shared control resolver digests into {@code inventory_version}. {@code pushedAt} and
 * {@code defaultBranch} are nullable, as GitHub reports them.
 */
public record RepositoryMetadata(
        long id,
        String fullName,
        boolean archived,
        boolean disabled,
        boolean isPrivate,
        String pushedAt,
        String defaultBranch) {
    private static final Pattern REPOSITORY = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");
    private static final int MAX_TEXT = 255;
    private static final long MAX_SAFE_INTEGER = 9_007_199_254_740_991L;

    public RepositoryMetadata {
        if (id <= 0 || id > MAX_SAFE_INTEGER) {
            throw invalid("repository id is invalid");
        }
        if (fullName == null || !REPOSITORY.matcher(fullName).matches()) {
            throw invalid("repository name must use owner/repository form");
        }
        requireText(pushedAt);
        requireText(defaultBranch);
    }

    public String owner() {
        return fullName.substring(0, fullName.indexOf('/'));
    }

    private static void requireText(String value) {
        if (value == null) {
            return;
        }
        if (value.length() > MAX_TEXT) {
            throw invalid("repository metadata is too long");
        }
        for (int index = 0; index < value.length(); index++) {
            char current = value.charAt(index);
            if (Character.isLowSurrogate(current)) {
                throw invalid("repository metadata is not well-formed text");
            }
            if (Character.isHighSurrogate(current)) {
                if (index + 1 >= value.length() || !Character.isLowSurrogate(value.charAt(index + 1))) {
                    throw invalid("repository metadata is not well-formed text");
                }
                index++;
            }
        }
    }

    private static InventoryUnavailableException invalid(String message) {
        return new InventoryUnavailableException("inventory-response-invalid", message);
    }
}
