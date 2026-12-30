package org.cao.backend.canonical;

import java.nio.file.Path;
import java.util.Map;
import org.cao.backend.operational.PostgresEndpoint;

/**
 * Operator entry point. {@code provision} and {@code grant-runtime} need the schema owner's
 * connection; {@code ingest <directory> [--force]} needs only the runtime login. All use
 * {@code CAO_POSTGRES_URL} and {@code CAO_DATABASE_NAMESPACE} (default {@code hosted-dashboard}).
 */
public final class CanonicalMain {
    private CanonicalMain() { }

    public static void main(String[] args) {
        System.exit(run(args, System.getenv(), System.out));
    }

    static int run(String[] args, Map<String, String> env, java.io.PrintStream out) {
        try {
            String url = env.get("CAO_POSTGRES_URL");
            if (url == null || url.isBlank() || args.length == 0) {
                throw new CanonicalInputException(
                    "usage: CAO_POSTGRES_URL=... CanonicalMain provision | grant-runtime <role> | ingest <dir> [--force]");
            }
            PostgresEndpoint endpoint = PostgresEndpoint.parse(url);
            String namespace = env.getOrDefault("CAO_DATABASE_NAMESPACE", "hosted-dashboard");
            switch (args[0]) {
                case "provision":
                    CanonicalBootstrap.provision(endpoint, namespace);
                    out.println("canonical namespace provisioned");
                    return 0;
                case "grant-runtime":
                    if (args.length != 2) {
                        throw new CanonicalInputException("grant-runtime requires exactly one role");
                    }
                    CanonicalBootstrap.grantRuntime(endpoint, args[1]);
                    out.println("runtime privileges granted");
                    return 0;
                case "ingest":
                    return ingest(args, endpoint, namespace, out);
                default:
                    throw new CanonicalInputException("unknown command: " + args[0]);
            }
        } catch (CanonicalInputException | CanonicalStoreException e) {
            System.err.println("error: " + e.getMessage());
            return 1;
        }
    }

    private static int ingest(String[] args, PostgresEndpoint endpoint, String namespace,
                              java.io.PrintStream out) {
        boolean force = args.length == 3 && "--force".equals(args[2]);
        if (args.length < 2 || args.length > 3 || args.length == 3 && !force) {
            throw new CanonicalInputException("usage: ingest <directory> [--force]");
        }
        PostgresCanonicalStore store = PostgresCanonicalStore.open(endpoint, namespace);
        CanonicalState state = store.publish(CanonicalSnapshot.read(Path.of(args[1])), force);
        out.println("published revision=" + state.revision() + " dataRevision=" + state.dataRevision()
            + " counts=" + state.counts());
        return 0;
    }
}
