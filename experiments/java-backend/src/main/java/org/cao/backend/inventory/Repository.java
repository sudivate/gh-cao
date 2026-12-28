package org.cao.backend.inventory;

import java.util.regex.Pattern;

/**
 * Repository metadata read by an inventory adapter. Field names on the wire follow the GitHub REST
 * repository object subset recorded by the CAO precompute ({@code id, full_name, archived, disabled,
 * private, pushed_at, default_branch}).
 */
public record Repository(
        long id,
        String fullName,
        boolean archived,
        boolean disabled,
        boolean isPrivate,
        String pushedAt,
        String defaultBranch) {
    private static final Pattern FULL_NAME = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");

    public Repository {
        if (id <= 0 || fullName == null || !FULL_NAME.matcher(fullName).matches()) {
            throw new InventoryUnavailableException(
                    "repository metadata is malformed", "inventory-response-invalid");
        }
    }
}
