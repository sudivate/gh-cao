package org.cao.backend.canonical;

import java.time.Instant;
import java.util.Map;
import java.util.Optional;

/**
 * Published canonical dataset state ({@code cao_state}); {@code ready} is true once a revision has
 * been published. Counts cover only the collections this backend stores.
 */
public record CanonicalState(boolean ready, long revision, String dataRevision,
    Optional<Instant> evaluatedAt, Map<String, Integer> counts) {

    /** State of a namespace that has never published a snapshot. */
    public static CanonicalState unpublished() {
        return new CanonicalState(false, 0, "", Optional.empty(), Map.of());
    }
}
