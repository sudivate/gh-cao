package org.cao.backend.policy;

import java.util.LinkedHashMap;
import java.util.Locale;
import java.util.Map;
import java.util.regex.Pattern;

/**
 * Fail-closed policy resolution for a standalone workflow (specs/control-architecture.md CAO-EXE-005,
 * §5.4, §6.2, §7). Precedence: schema defaults, control defaults, workflow policy, exact target,
 * workflow {@code max-mode}; requests then only narrow. Campaign declarations are never consulted.
 */
public final class StandaloneResolver {
    private static final Pattern SLUG = Pattern.compile("^[a-z0-9]+(?:-[a-z0-9]+)*$");

    private StandaloneResolver() { }

    public static StandaloneResolution resolve(ControlPolicy policy, StandaloneRequest request) {
        if (policy == null || request == null) {
            throw new PolicyException("policy and request are required");
        }
        PolicyResolver.requireRepository(request.controlRepository(), "control repository");
        if (request.workflow() == null || !SLUG.matcher(request.workflow()).matches()) {
            throw new PolicyException("workflow identity must be a static kebab-case slug");
        }
        requireWorkflowReference(request);
        if ("debug".equals(request.safeOutputMode())) {
            throw new PolicyException("debug requires a manual workflow_dispatch worker run");
        }
        ControlPolicy.Workflow workflow = policy.workflows().get(request.workflow());
        if (workflow == null) {
            return StandaloneResolution.denied("workflow-undeclared", request, policy.digest());
        }
        if (!workflow.enabled()) {
            return StandaloneResolution.denied("workflow-disabled", request, policy.digest());
        }
        if (request.targetRepository() != null) {
            PolicyResolver.requireRepository(request.targetRepository(), "target_repo");
            PolicyResolver.validateScope(policy.scope(), request.controlRepository(), request.targetRepository());
        }

        Mode mode = first(workflow.mode(), policy.defaults().mode(), Mode.REVIEW);
        Map<String, Mode> targets = new LinkedHashMap<>(workflow.targets());
        if (request.targetRepository() != null) {
            Mode exact = targets.get(request.targetRepository().toLowerCase(Locale.ROOT));
            if (exact != null) {
                mode = exact;
            }
        }
        if (workflow.maxMode() != null) {
            mode = mode.lesser(workflow.maxMode());
            targets.replaceAll((repository, value) -> value.lesser(workflow.maxMode()));
        }
        if (request.safeOutputMode() != null && !request.safeOutputMode().isEmpty()) {
            Mode requested = Mode.parse(request.safeOutputMode(), "safe_output_mode");
            if (requested.ordinal() > mode.ordinal()) {
                throw new PolicyException("safe_output_mode exceeds checked-in policy");
            }
            mode = requested;
            Mode ceiling = requested;
            targets.replaceAll((repository, value) -> value.lesser(ceiling));
        }
        int maxRepositories = PolicyResolver.narrow(
                first(workflow.maxRepositories(), policy.defaults().maxRepositories(), 1),
                request.maxRepositories(), "max_repositories", 1000);
        int rollout = PolicyResolver.narrow(
                first(workflow.rolloutPercent(), policy.defaults().rolloutPercent(), 100),
                request.rolloutPercent(), "rollout_percent", 100);
        return new StandaloneResolution(true, "authorized", request.workflow(), request.controlRepository(),
                request.targetRepository(), mode, Map.copyOf(targets), maxRepositories, rollout, policy.scope(),
                policy.inventory(), policy.digest());
    }

    /** The static slug must match the running compiled workflow reference exactly (CAO-EXE-005). */
    private static void requireWorkflowReference(StandaloneRequest request) {
        String prefix = request.controlRepository() + "/.github/workflows/" + request.workflow() + ".lock.yml@";
        String reference = request.workflowRef();
        if (reference == null || !reference.startsWith(prefix) || reference.length() == prefix.length()) {
            throw new PolicyException("standalone workflow identity must match GITHUB_WORKFLOW_REF");
        }
    }

    @SafeVarargs
    private static <T> T first(T... values) {
        for (T value : values) {
            if (value != null) {
                return value;
            }
        }
        throw new IllegalStateException("no default");
    }
}
