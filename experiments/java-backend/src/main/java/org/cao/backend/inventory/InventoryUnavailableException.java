package org.cao.backend.inventory;

/** Required inventory evidence is missing or malformed; callers must fail closed. Messages never carry secrets. */
public final class InventoryUnavailableException extends RuntimeException {
    private static final long serialVersionUID = 1L;

    private final String code;

    public InventoryUnavailableException(String code, String message) {
        super(message);
        this.code = code;
    }

    /** Stable machine-readable reason such as {@code inventory-unavailable}. */
    public String code() {
        return code;
    }
}
