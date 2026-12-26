#!/usr/bin/env node
// Reuse PR package selection on main only with the last successful CI tree.
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("..", import.meta.url));
const event = process.env.EVENT_NAME;
let base;
try {
  if (event === "pull_request") {
    base = "HEAD^1";
  } else if (event === "push" && /^[a-f0-9]{40}$/.test(process.env.PUSH_BASE_SHA ?? "")) {
    base = process.env.PUSH_BASE_SHA;
    try {
      execFileSync("git", ["cat-file", "-e", `${base}^{commit}`], { cwd: root, stdio: "pipe" });
    } catch {
      // Workers check out shallowly. Fetch this exact tree, not a moving ref.
      execFileSync("git", ["fetch", "--no-tags", "--depth=1", "origin", base], { cwd: root, stdio: "pipe" });
    }
  } else {
    console.log("ALL");
  }
  if (base) {
    const output = execFileSync(process.execPath, ["scripts/go-affected-packages.mjs", "--base", base], {
      cwd: root, encoding: "utf8", stdio: ["ignore", "pipe", "inherit"],
    });
    process.stdout.write(output);
  }
} catch (error) {
  console.error(`[go-scope] mode=all (${error.message})`);
  console.log("ALL");
}
