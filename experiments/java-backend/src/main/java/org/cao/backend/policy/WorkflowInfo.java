package org.cao.backend.policy;

/** Control-repository Actions workflow evidence; {@code state} is the GitHub workflow state string. */
public record WorkflowInfo(long id, String name, String path, String state) { }
