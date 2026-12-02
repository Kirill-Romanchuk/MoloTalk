import type { FullResult, Reporter, TestCase, TestResult, TestStep } from "@playwright/test/reporter";
import { appendFileSync } from "node:fs";

const recordedSteps = new Set([
  "registration", "live-delivery", "reconnect", "logout",
  "group-setup", "group-role", "group-membership", "group-removal", "group-reconnect",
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

  onEnd(result: FullResult) {
    this.record(`browser scenario ${result.status === "passed" ? "ok" : "failed"} ${Math.max(0, Math.round(result.duration))}ms`);
  }
}
