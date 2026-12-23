package org.cao.backend.policy;

import java.util.regex.Pattern;

/**
 * Repository metadata evidence supplied by an inventory adapter. Field set mirrors the identity the
 * control plane digests (id, full name, archived, disabled, private, pushed_at, default branch).
 */
public record RepositoryInfo(
        long id,
        String fullName,
        boolean archived,
        boolean disabled,
        boolean isPrivate,
        String pushedAt,
        String defaultBranch) {
    private static final Pattern REPOSITORY = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");

    public RepositoryInfo {
        if (id <= 0 || fullName == null || !REPOSITORY.matcher(fullName).matches()) {
            throw new PolicyException("repository metadata is malformed");
        }
    }
}
