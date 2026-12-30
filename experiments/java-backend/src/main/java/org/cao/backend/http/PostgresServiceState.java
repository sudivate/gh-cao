package org.cao.backend.http;

import java.util.Optional;
import org.cao.backend.canonical.CanonicalState;
import org.cao.backend.canonical.CanonicalStorage;
import org.cao.backend.canonical.CanonicalStoreException;
import org.cao.backend.operational.OperationalStoreException;
import org.cao.backend.operational.PostgresOperationalStore;

/**
 * Readiness facts backed by real PostgreSQL stores. Operational connectivity and the active
 * canonical dataset are probed on every call, so a lost database or an unpublished dataset turns
 * health and readiness unavailable immediately. Without a canonical store the data state is
 * unavailable. If the canonical probe itself fails the dataset is unavailable and no rebuild is
 * claimed, because the state is unknown rather than known to be absent.
 */
public final class PostgresServiceState implements ServiceState {
    private final PostgresOperationalStore store;
    private final CanonicalStorage canonical;

    public PostgresServiceState(PostgresOperationalStore store) {
        this(store, null);
    }

    public PostgresServiceState(PostgresOperationalStore store, CanonicalStorage canonical) {
        this.store = store;
        this.canonical = canonical;
    }

    @Override
    public Operational operational() {
        try {
            store.ping();
            return new Operational(true, true);
        } catch (OperationalStoreException e) {
            return new Operational(false, false);
        }
    }

    @Override
    public Data data() {
        if (canonical == null) {
            return new Data(false, false, Optional.empty());
        }
        try {
            CanonicalState active = canonical.state();
            return new Data(active.ready(), !active.ready(), active.ready()
                ? active.evaluatedAt() : Optional.empty());
        } catch (CanonicalStoreException e) {
            return new Data(false, false, Optional.empty());
        }
    }
}
