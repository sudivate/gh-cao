package org.cao.backend.inventory;

/** Required repository inventory could not be read or was invalid; callers must fail before any model run. */
public final class InventoryUnavailableException extends RuntimeException {
    private static final long serialVersionUID = 1L;

    public InventoryUnavailableException(String message) {
        super(message);
    }
}
