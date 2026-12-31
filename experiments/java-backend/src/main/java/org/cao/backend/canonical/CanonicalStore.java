package org.cao.backend.canonical;

import java.nio.file.Path;

/**
 * Domain contract for canonical snapshot storage: atomic whole-snapshot publication and the
 * published state. Adapters keep their transport and SQL private.
 */
public interface CanonicalStore {

    /**
     * Verifies and atomically publishes a snapshot directory. Either every record is stored and a
     * new revision is published, or the previously published state is left untouched. The same
     * content identity is a no-op unless {@code force} is set.
     */
    IngestResult ingest(Path snapshotDirectory, boolean force);

    /** Current published state, read in a single consistent transaction. */
    CanonicalState state();

    /** Outcome of {@link #ingest}: the active state and whether this call replaced the dataset. */
    record IngestResult(CanonicalState state, boolean published) { }
}
