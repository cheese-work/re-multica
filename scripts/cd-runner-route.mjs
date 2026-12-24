// Checks, before a build is queued, that the build runner label reaches a runner the
// qualification gate accepts. Run it after changing a runner label or CD_BUILD_* variable,
// and when a build is refused or stays queued:
//
//   gh api --paginate --slurp "orgs/$ORG/actions/runners?per_page=100" |
//     RUNNER_LABEL="$(gh variable get CD_BUILD_RUNNER_LABEL)" \
//     ALLOWED_RUNNERS="$(gh variable get CD_BUILD_RUNNERS)" node scripts/cd-runner-route.mjs
//
// The token must be allowed to list organization runners; a workflow's GITHUB_TOKEN is not.
// Set the label where the runner gets it at registration. An ephemeral runner registers again
// after every job, so a label added or removed through the API lasts for one job only.
import { readFileSync, realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { GateError, host } from "./cd-qualify.mjs";

// What the build job's `runs-on` asks for besides the label, and the facts host() reads
// from a runner those labels select.
const RUNS_ON = ["self-hosted", "linux", "x64"];
const FACTS = { RUNNER_ENVIRONMENT: "self-hosted", RUNNER_OS: "Linux", RUNNER_ARCH: "X64", MACHINE: "x86_64", DOCKER_ARCH: "amd64" };

export function route(runners, env) {
  const label = env.RUNNER_LABEL ?? "";
  if (!label) throw new GateError("RUNNER_LABEL is unset");
  const wanted = [...RUNS_ON, label.toLowerCase()];
  const carriers = runners.filter((r) => {
    const has = new Set(r.labels.map((l) => l.name.toLowerCase()));
    return wanted.every((l) => has.has(l));
  });
  const errors = [];
  if (!carriers.some((r) => r.status === "online")) {
    errors.push(`no online runner carries ${label}, so the build stays queued (an ephemeral runner is briefly absent between jobs: check again)`);
  }
  // Offline carriers count: one that comes back can take the next build.
  for (const { name } of carriers) {
    try {
      host({ ...FACTS, RUNNER_NAME: name, ALLOWED_RUNNERS: env.ALLOWED_RUNNERS });
    } catch (err) {
      if (!(err instanceof GateError)) throw err;
      errors.push(`${name} carries ${label} but the gate refuses it: ${err.message}`);
    }
  }
  if (errors.length) throw new GateError(errors.join("\n"));
  return carriers.map((r) => r.name);
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  try {
    // One page is an object, `--slurp` gives an array of them.
    const runners = [JSON.parse(readFileSync(0, "utf8"))].flat().flatMap((page) => page.runners);
    console.log(`${process.env.RUNNER_LABEL} routes to: ${route(runners, process.env).join(", ")}`);
  } catch (err) {
    if (!(err instanceof GateError)) throw err;
    for (const line of err.message.split("\n")) console.error(`::error::${line}`);
    process.exit(1);
  }
}
