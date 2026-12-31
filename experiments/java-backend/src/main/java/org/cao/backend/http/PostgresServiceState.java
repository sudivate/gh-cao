package org.cao.backend.http;

import java.util.Optional;
import org.cao.backend.canonical.CanonicalException;
import org.cao.backend.canonical.CanonicalState;
import org.cao.backend.canonical.CanonicalStore;
import org.cao.backend.operational.OperationalStoreException;
import org.cao.backend.operational.PostgresOperationalStore;

/**
 * Readiness facts backed by real PostgreSQL adapters. Operational connectivity and the published
 * canonical revision are read on every call, so a lost database or an unpublished dataset is
 * reported immediately. A canonical read failure reports data unavailable without claiming that a
 * rebuild is required, since the published state is then unknown rather than missing.
 */
public final class PostgresServiceState implements ServiceState {
    private final PostgresOperationalStore operational;
    private final CanonicalStore canonical;

    public PostgresServiceState(PostgresOperationalStore operational, CanonicalStore canonical) {
        this.operational = operational;
        this.canonical = canonical;
    }

    @Override
    public Operational operational() {
        try {
            operational.ping();
            return new Operational(true, true);
        } catch (OperationalStoreException e) {
            return new Operational(false, false);
        }
    }

    @Override
    public Data data() {
        try {
            CanonicalState state = canonical.state();
            return new Data(state.ready(), !state.ready(), state.evaluatedAt());
        } catch (CanonicalException e) {
            return new Data(false, false, Optional.empty());
        }
    }
}
