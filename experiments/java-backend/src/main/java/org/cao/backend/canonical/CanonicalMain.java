package org.cao.backend.canonical;

import java.nio.file.Path;
import java.util.Map;
import org.cao.backend.operational.PostgresEndpoint;

/**
 * Operator command line for canonical storage. {@code bootstrap} runs the owner-only DDL;
 * {@code ingest DIRECTORY [--force]} verifies and publishes a snapshot with the runtime login.
 * The connection comes from {@code CAO_POSTGRES_URL} and the namespace from
 * {@code CAO_DATABASE_NAMESPACE} (default {@code hosted-dashboard}); neither belongs in arguments.
 */
public final class CanonicalMain {
    private CanonicalMain() { }

    public static void main(String[] args) {
        Map<String, String> env = System.getenv();
        PostgresEndpoint endpoint = PostgresEndpoint.parse(env.get("CAO_POSTGRES_URL"));
        String namespace = env.getOrDefault("CAO_DATABASE_NAMESPACE", "hosted-dashboard");
        if (args.length == 1 && "bootstrap".equals(args[0])) {
            CanonicalBootstrap.provision(endpoint);
            System.out.println("canonical storage provisioned");
        } else if (args.length >= 2 && "ingest".equals(args[0])
            && (args.length == 2 || args.length == 3 && "--force".equals(args[2]))) {
            CanonicalStore.IngestResult result = PostgresCanonicalStore.open(endpoint, namespace)
                .ingest(Path.of(args[1]), args.length == 3);
            System.out.println((result.published() ? "published revision " : "already current at revision ")
                + result.state().revision() + " " + result.state().dataRevision());
        } else {
            System.err.println("usage: CanonicalMain bootstrap | ingest DIRECTORY [--force]");
            System.exit(2);
        }
    }
}
