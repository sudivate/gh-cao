package org.cao.backend.canonical;

import java.time.Instant;
import java.util.Map;
import java.util.Optional;

/** Active canonical dataset facts (the Go {@code postgresx.State} subset), all derived from published state. */
public record CanonicalState(boolean ready, long revision, String dataRevision,
                             Optional<Instant> evaluatedAt, Map<String, Long> counts) {

    /** A provisioned namespace with no successful publication yet. */
    public static CanonicalState empty() {
        return new CanonicalState(false, 0, "", Optional.empty(), Map.of());
    }
}
