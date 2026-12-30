package org.cao.backend.canonical;

/** Source evidence is malformed, unverifiable or unsupported; nothing was published. */
public final class CanonicalInputException extends RuntimeException {
    private static final long serialVersionUID = 1L;

    public CanonicalInputException(String message) {
        super(message);
    }

    public CanonicalInputException(String message, Throwable cause) {
        super(message, cause);
    }
}
