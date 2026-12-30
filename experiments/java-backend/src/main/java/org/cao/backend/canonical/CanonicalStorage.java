package org.cao.backend.canonical;

/** Domain-owned canonical dataset contract; adapters keep SQL and drivers behind it. */
public interface CanonicalStorage {

    /** Active published state; {@link CanonicalState#empty()} before the first publication. */
    CanonicalState state();

    /**
     * Atomically replaces the namespace's canonical rows with a verified snapshot. The prior state
     * stays active when validation or storage fails. An identical content revision is a no-op unless
     * {@code force} is set.
     */
    CanonicalState publish(CanonicalSnapshot snapshot, boolean force);
}
