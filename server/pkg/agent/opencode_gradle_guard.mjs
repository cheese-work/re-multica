import { execFileSync } from "node:child_process";
import { statSync } from "node:fs";
import { dirname, resolve } from "node:path";

export default async function gradleGuard({ directory }) {
  return {
    "tool.execute.before": async ({ tool }, { args }) => {
      if (!["bash", "read", "grep"].includes(tool)) return;

      // OpenCode grep searches a file argument's parent directory.
      if (tool === "grep" && args.path) {
        const path = resolve(directory, args.path);
        if (statSync(path, { throwIfNoEntry: false })?.isFile()) {
          args = { ...args, path: dirname(path) };
        }
      }

      let decision;
      try {
        const output = execFileSync(process.env.MULTICA_CLI_PATH, ["ci-wait-hook"], {
          input: JSON.stringify({ cwd: directory, tool_name: tool, tool_input: args }),
          encoding: "utf8",
          timeout: 5000,
          windowsHide: true,
          stdio: ["pipe", "pipe", "pipe"],
        });
        decision = output ? JSON.parse(output).hookSpecificOutput : undefined;
      } catch {
        throw new Error("The Multica Gradle properties guard could not check this tool call.");
      }
      if (decision?.permissionDecision === "deny") {
        throw new Error(decision.permissionDecisionReason);
      }
    },
  };
}
