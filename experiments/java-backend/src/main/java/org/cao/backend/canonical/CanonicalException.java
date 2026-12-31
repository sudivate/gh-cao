package org.cao.backend.canonical;

/** Canonical ingestion or storage failure. Messages never contain row data or credentials. */
public final class CanonicalException extends RuntimeException {
    private static final long serialVersionUID = 1L;

    public CanonicalException(String message) {
        super(message);
    }

    public CanonicalException(String message, Throwable cause) {
        super(message, cause);
    }
}
