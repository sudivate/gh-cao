package org.cao.backend.policy;

import java.util.Map;

/**
 * Outcome of standalone policy resolution. Denials are expected outcomes (native noop, no model
 * invocation); fatal errors are thrown as {@link PolicyException}.
 *
 * @param mode effective default mode for targets without an exact declaration
 * @param targetModes exact-target modes already narrowed by the worker ceiling and the request mode
 */
public record StandaloneResolution(
        boolean authorized,
        String reason,
        String workflow,
        String controlRepository,
        String targetRepository,
        Mode mode,
        Map<String, Mode> targetModes,
        int maxRepositories,
        int rolloutPercent,
        ControlPolicy.Scope scope,
        ControlPolicy.Inventory inventory,
        String policyDigest) {

    static StandaloneResolution denied(String reason, StandaloneRequest request, String digest) {
        return new StandaloneResolution(false, reason, request.workflow(), request.controlRepository(),
                request.targetRepository(), Mode.REVIEW, Map.of(), 0, 0,
                new ControlPolicy.Scope(java.util.List.of(), java.util.List.of()),
                ControlPolicy.Inventory.DEFAULTS, digest);
    }
}
