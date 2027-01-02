package org.cao.backend.inventory;

import java.util.regex.Pattern;

/**
 * Repository identity and state as read by the inventory boundary (the field set of the Go/JS
 * {@code loadRepository}). Nullable members mirror GitHub's JSON nulls.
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
    private static final long MAX_SAFE_ID = 9_007_199_254_740_991L;

    public RepositoryMetadata {
        if (id <= 0 || id > MAX_SAFE_ID) {
            throw new IllegalArgumentException("repository id must be a positive safe integer");
        }
        if (fullName == null || !REPOSITORY.matcher(fullName).matches()) {
            throw new IllegalArgumentException("repository full name must use owner/repository form");
        }
    }
}
