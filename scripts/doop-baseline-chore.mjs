// Called only by the serialized CD baseline job, using a service CLI identity.
import { execFileSync } from "node:child_process";
import { mkdtempSync, writeFileSync, rmSync } from "node:fs";
import { join } from "node:path";

const PROJECT = "079d24d1-f35b-4d06-a32f-8a6f3bd94dbf";
const WORKER = "4fafa1d9-9de6-4f3f-91c5-ca09be6f7605";
const PREFIX = "chore(doop): update the Baseline page to deployed re-multica ";
const BEGIN = "<!-- baseline-target -->";
const END = "<!-- /baseline-target -->";

export function serviceCLI(...args) {
  const executable = process.env.MULTICA_CLI_PATH;
  if (!executable) throw new Error("DOOP_BASELINE_CLI is not configured; SysAdminus must provide a service identity.");
  const dir = mkdtempSync(join(process.cwd(), ".baseline-chore-"));
  try {
    const index = args.indexOf("--description");
    if (index !== -1) {
      const file = join(dir, "description.md");
      writeFileSync(file, args[index + 1]);
      args.splice(index, 2, "--description-file", file);
    }
    return JSON.parse(execFileSync(executable, [...args, "--output", "json"], {
      encoding: "utf8", timeout: 30000, stdio: ["ignore", "pipe", "pipe"],
    }));
  } catch {
    // Do not echo CLI output or command arguments: credentials belong to the wrapper.
    throw new Error(`Baseline chore CLI ${args[1]} failed; inspect service access before retrying.`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

export function ensureChore(receipt, run, cli = serviceCLI) {
  const { from, to, report, files = [] } = receipt;
  if (!/^[a-f0-9]{40}$/.test(to) || (from && !/^[a-f0-9]{40}$/.test(from))) throw new Error("Invalid Baseline receipt SHA");
  const chores = [];
  for (let offset = 0; ; offset += 100) {
    const page = cli("issue", "list", "--project", PROJECT, "--include-closed", "--limit", "100", "--offset", String(offset));
    if (!Array.isArray(page.issues) || !Number.isInteger(page.total)) throw new Error("Incomplete Baseline issue listing");
    chores.push(...page.issues.filter((i) => i.title.startsWith(PREFIX)));
    if (offset + page.issues.length >= page.total && !page.has_more) break;
    if (!page.issues.length) throw new Error("Incomplete Baseline issue listing");
  }
  const open = chores.filter((i) => !["done", "cancelled"].includes(i.status_category));
  if (open.length > 1) throw new Error("Multiple open Baseline chores; reconcile before retrying.");
  const details = chores.map((i) => cli("issue", "get", i.id));
  // Source refs and comparison URLs describe the diff, not a previously filed target.
  const seen = details.find((i) => i.title === PREFIX + to || i.description?.split("\n")
    .filter((line) => !/^(Recorded ref:|UI diff:)/.test(line)).join("\n").includes(to));
  const existing = open[0] && details.find((i) => i.id === open[0].id);
  if (seen && (!existing || seen.id === existing.id && seen.title === PREFIX + to)) {
    return `Baseline chore already recorded: ${seen.identifier}`;
  }
  const history = existing?.description?.match(/^Targets: (.+)$/m)?.[1] ?? "";
  const targets = [...new Set([...history.split(" "), to].filter(Boolean))].join(" ");
  const section = [BEGIN, `Targets: ${targets}`, `Recorded ref: ${from || "missing"}`, `Target ref: ${to}`,
    "Canvas: https://doop.design/c/JQmO0HcJLF?page=fFLeS-Ito5", `Deploy run: ${run}`,
    from ? `UI diff: https://github.com/cheese-work/re-multica/compare/${from}...${to}` : "Baseline ref missing; establish coverage first.",
    ...files.map((file) => `- ${file}`), "", report, END].join("\n");
  const old = existing?.description ?? "";
  const start = old.indexOf(BEGIN);
  const end = old.indexOf(END, start);
  if (start !== -1 && end === -1) throw new Error("Malformed Baseline target section");
  const description = start === -1 ? `${old}\n\n${section}`.trim() : old.slice(0, start) + section + old.slice(end + END.length);
  if (existing) {
    // Preserve manual checklists; refuse concurrent edits. Updating the target does not start a second worker.
    cli("issue", "update", existing.id, "--description", description, "--description-base-revision", String(existing.description_revision), "--no-start");
    cli("issue", "update", existing.id, "--title", PREFIX + to, "--no-start");
    return `Baseline chore target updated: ${existing.identifier}`;
  }
  const instruction = "Update the Baseline page with sample data only, then move doop-baseline to the deployed SHA. Re-read this target and verify the live deployment before moving the ref. Do not close until both page and ref match.\n\n";
  const created = cli("issue", "create", "--title", PREFIX + to, "--description", instruction + description,
    "--project", PROJECT, "--assignee-id", WORKER, "--status", "todo");
  return `Baseline chore created: ${created.identifier}`;
}
