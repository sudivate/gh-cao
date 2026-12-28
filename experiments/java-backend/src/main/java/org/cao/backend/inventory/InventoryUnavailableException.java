package org.cao.backend.inventory;

/**
 * Required inventory evidence is unavailable, partial or malformed. Callers must fail before model
 * invocation and must not dispatch from a partial inventory (specs/control-architecture.md §4.5, §7).
 */
public final class InventoryUnavailableException extends RuntimeException {
    private static final long serialVersionUID = 1L;
    private final String code;

    public InventoryUnavailableException(String message, String code) {
        super(message);
        this.code = code;
    }

    /** Stable diagnostic code, for example {@code inventory-unavailable}. */
    public String code() {
        return code;
    }
}
