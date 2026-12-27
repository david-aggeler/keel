package agent

// SetInferenceProbeDeclared is the package-internal test hook of
// keel/requirement-236: it forces whether the agent name (claude, codex or
// agy) declares inference_probe and returns the restore function. It exists
// only in test builds. A test that calls it must not run in parallel.
var SetInferenceProbeDeclared = setProbeDeclared
