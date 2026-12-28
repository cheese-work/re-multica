#!/usr/bin/env node
// Import graphs omit tests that build a CLI or scan source without importing
// it. Keep main and full events on ALL until those dependencies are modeled.
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("..", import.meta.url));
if (process.env.EVENT_NAME !== "pull_request") {
  console.log("ALL");
} else {
  try {
    const output = execFileSync(process.execPath, ["scripts/go-affected-packages.mjs", "--base", "HEAD^1"], {
      cwd: root, encoding: "utf8", stdio: ["ignore", "pipe", "inherit"],
    });
    process.stdout.write(output);
  } catch (error) {
    console.error(`[go-scope] mode=all (${error.message})`);
    console.log("ALL");
  }
}
