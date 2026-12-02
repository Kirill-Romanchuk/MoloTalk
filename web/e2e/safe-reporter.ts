import type { FullResult, Reporter, TestCase, TestResult, TestStep } from "@playwright/test/reporter";
import { appendFileSync } from "node:fs";

const recordedSteps = new Set([
  "registration", "live-delivery", "reconnect", "logout",
  "group-setup", "group-role", "group-membership", "group-removal", "group-reconnect",
  "avatar-setup", "avatar-upload", "avatar-commit-retry", "avatar-reconcile", "avatar-clear",
  "attachment-accepted", "attachment-restart", "attachment-group",
]);

export default class SafeReporter implements Reporter {
  constructor(private readonly options: { path: string }) {}

  printsToStdio() { return true; }

  private record(line: string) {
    appendFileSync(this.options.path, line + "\n", { mode: 0o600 });
  }

  onStepEnd(_test: TestCase, _result: TestResult, step: TestStep) {
    if (step.category === "test.step" && recordedSteps.has(step.title)) {
      this.record(`browser ${step.title} ${step.error ? "failed" : "ok"} ${Math.max(0, Math.round(step.duration))}ms`);
    }
  }

  onTestEnd(_test: TestCase, result: TestResult) {
    const latency = result.annotations.find(({ type }) => type === "avatar-visibility-ms")?.description;
    if (latency && /^[0-9]{1,5}$/u.test(latency)) this.record(`browser avatar-visibility ok ${latency}ms`);
  }

  onEnd(result: FullResult) {
    this.record(`browser scenario ${result.status === "passed" ? "ok" : "failed"} ${Math.max(0, Math.round(result.duration))}ms`);
  }
}
