package org.cao.backend.policy;

import java.util.Optional;

/** Domain-owned evidence contract: is a non-central review destination repository private? */
@FunctionalInterface
public interface RepositoryVisibility {
    /** Empty means the repository is inaccessible or unknown; callers must fail closed. */
    Optional<Boolean> isPrivate(String repository);
}
