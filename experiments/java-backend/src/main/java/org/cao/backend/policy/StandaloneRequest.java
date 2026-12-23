package org.cao.backend.policy;

/**
 * Static identity plus dispatch narrowing for a standalone workflow (specs/control-architecture.md CAO-EXE-005).
 * Request fields are narrowing-only and null when absent.
 *
 * @param controlRepository owner/repository running the workflow
 * @param workflow static compiled workflow slug
 * @param workflowRef verified {@code GITHUB_WORKFLOW_REF}; must name the same slug in the control repository
 * @param targetRepository optional single requested target
 * @param safeOutputMode requested mode string exactly as supplied ("debug" is rejected)
 * @param maxRepositories requested repository ceiling
 * @param rolloutPercent requested rollout ceiling
 */
public record StandaloneRequest(
        String controlRepository,
        String workflow,
        String workflowRef,
        String targetRepository,
        String safeOutputMode,
        Integer maxRepositories,
        Integer rolloutPercent) { }
