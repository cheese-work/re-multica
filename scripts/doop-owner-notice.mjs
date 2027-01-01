import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import { link, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const ID = /^[a-zA-Z0-9_-]+$/;
const VERSION = /^[a-zA-Z0-9_.:-]{1,160}$/;
const HOST = /^(?:[a-z0-9-]+\.)+[a-z0-9-]+$/;
const UUID = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;

const ACTIVE_RUN_STATUSES = new Set(["queued", "dispatched", "running", "waiting_local_directory"]);

function hasReviewReplacement(run, runs) {
  const successors = new Map();
  for (const candidate of runs) {
    if (candidate.issue_id !== run.issue_id) continue;
    const parent = candidate.attribution?.retry_of_task_id ?? candidate.attribution?.rerun_of_task_id;
    if (!parent) continue;
    const attempts = successors.get(parent) ?? [];
    attempts.push(candidate);
    successors.set(parent, attempts);
  }

  // Only follow the native lineage of the specific review in the typed wait.
  const seen = new Set([run.id]);
  const remaining = [...(successors.get(run.id) ?? [])];
  while (remaining.length) {
    const attempt = remaining.pop();
    if (seen.has(attempt.id)) continue;
    seen.add(attempt.id);
    if (attempt.status === "completed" || ACTIVE_RUN_STATUSES.has(attempt.status)) return true;
    remaining.push(...(successors.get(attempt.id) ?? []));
  }
  return false;
}

function minuteInICT(instant) {
  const parts = new Intl.DateTimeFormat("en-GB", {
    timeZone: "Asia/Ho_Chi_Minh", hour: "numeric", minute: "numeric", hourCycle: "h23",
  }).formatToParts(instant);
  return 60 * Number(parts.find(part => part.type === "hour").value) +
    Number(parts.find(part => part.type === "minute").value);
}

function available(readyAt, now) {
  const ready = Date.parse(readyAt);
  if (!Number.isFinite(ready) || ready > now) return false;
  const minute = minuteInICT(now);
  if (minute < 540 || minute >= 1260) return false;
  const localDay = new Intl.DateTimeFormat("en-CA", { timeZone: "Asia/Ho_Chi_Minh" });
  if (localDay.format(now) !== localDay.format(ready)) return true;

  // Bundle earlier drafts at 09:00 or 14:00. Late drafts can still go out today.
  const readyMinute = minuteInICT(ready);
  if (readyMinute <= 540) return true;
  if (readyMinute <= 840) return minute >= 840;
  return minute >= readyMinute;
}

export function findReviewWait(prototype, waits) {
  const legacyId = UUID.test(prototype.review_wait ?? "") ? prototype.review_wait : null;
  const marker = `doop-ux-review:${prototype.version}`;
  // The native issue wakeup list sorts by creation time, oldest first.
  return waits.findLast(wait => wait.id === legacyId || wait.instruction?.split("\n", 1)[0] === marker);
}

function currentPageEvidence(prototype) {
  const comparison = prototype.ui_comparison;
  const { route, role, width, new_page: newPage, current_page: page } = comparison ?? {};
  if (typeof route !== "string" || !/^\/(?!\/)[^\s<>]{0,511}$/.test(route) ||
      !["owner", "admin", "member", "guest"].includes(role) ||
      !Number.isInteger(width) || width < 1 || width > 4096) {
    throw new Error("ui_comparison: give the draft route, role and viewport width");
  }
  if (newPage === true && page == null) return { route, role, width, new_page: true };
  if (newPage || page?.route !== route || page.role !== role || page.width !== width ||
      !/^[0-9a-f]{40}$/.test(page.commit ?? "") || !UUID.test(page.screenshot ?? "") ||
      page.screenshot === prototype.screenshot || !Array.isArray(page.controls) ||
      page.controls.length > 100 || page.controls.some(control => typeof control !== "string" || !control.trim())) {
    throw new Error("ui_comparison.current_page: attach a capture from main at the draft route, role and width, with its commit and controls");
  }
  return { route, role, width, current_page: page, adds_control: comparison.adds_control === true };
}

export function ownerNotices({ issue, owner, prototype, wait, run, runs = [], now, host = "doop.design" }) {
  if (!prototype || !UUID.test(issue) || !UUID.test(owner) ||
      !VERSION.test(prototype.version ?? "") || !UUID.test(prototype.screenshot ?? "") ||
      prototype.problems !== 0 || !Number.isInteger(prototype.interactions) ||
      prototype.interactions < 1 || !ID.test(prototype.start ?? "") ||
      !ID.test(prototype.canvas ?? "") ||
      !HOST.test(host) || prototype.host !== host) {
    return [];
  }

  const comparison = currentPageEvidence(prototype);
  if (!available(prototype.ready_at, now)) return [];

  const url = `https://${prototype.host}/c/${prototype.canvas}/proto?frame=${prototype.start}`;
  const scope = { issue, recipient: owner, version: prototype.version };
  const notices = [{
    ...scope, kind: "draft", screenshot: prototype.screenshot, url,
    ui_comparison: comparison,
    message: [
      `Bản nháp thiết kế, chưa được duyệt. [Mở prototype](${url}).`,
      comparison.new_page ? "Trang mới." : `Trang hiện tại tại commit ${comparison.current_page.commit}.`,
      comparison.adds_control ? "Bạn muốn gộp, đặt chung nhóm hay giữ riêng hai chức năng?" : "",
    ].filter(Boolean).join(" "),

  }];

  if (run && wait?.filter_task_id === run.id && run.issue_id === issue &&
      UUID.test(wait.agent_id ?? "") && wait.on_timeout === "wake" &&
      wait.event_types?.includes("task.cancelled") &&
      wait.event_types?.includes("task.failed") && Number.isFinite(Date.parse(wait.expires_at))) {
    const reason = {
      cancelled: "Lượt duyệt UX đã bị hủy.",
      failed: "Lượt duyệt UX gặp lỗi.",
    }[run.status] ?? (
      ACTIVE_RUN_STATUSES.has(run.status) &&
      now >= new Date(wait.expires_at) ? "Lượt duyệt UX đã quá hạn." : null
    );
    const interruptedAt = ["cancelled", "failed"].includes(run.status)
      ? run.completed_at ?? wait.disabled_at
      : wait.expires_at;
    if (reason && available(interruptedAt, now) && !hasReviewReplacement(run, runs)) {
      notices.push({
        ...scope, kind: "review-interrupted",
        message: `${reason} Bạn muốn thử lại lượt duyệt UX hay đợi bản thiết kế tiếp theo?`,
      });
    }
  }
  return notices;
}

export async function recordNotices(directory, notices) {
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const staging = await mkdtemp(join(directory, ".staging-"));
  try {
    for (const notice of notices) {
      const versionKey = createHash("sha256").update(notice.version).digest("hex");
      const name = `${notice.issue}.${versionKey}.${notice.kind}.json`;
      const source = join(staging, name);
      await writeFile(source, JSON.stringify(notice) + "\n", { mode: 0o600 });
      try {
        await link(source, join(directory, name));
        console.log(JSON.stringify(notice));
      } catch (error) {
        if (error.code !== "EEXIST") throw error;
      }
    }
  } finally {
    await rm(staging, { recursive: true });
  }
}

async function main() {
  const [issueRef, owner, directory] = process.argv.slice(2);
  if (!issueRef || !UUID.test(owner ?? "") || !directory || !process.env.MULTICA_CLI_PATH) {
    throw new Error("Usage: node scripts/doop-owner-notice.mjs ISSUE|--all OWNER_UUID LOG_DIRECTORY");
  }

  function read(...args) {
    return JSON.parse(execFileSync(process.env.MULTICA_CLI_PATH, [
      "issue", ...args, "--output", "json",
    ], { encoding: "utf8" }));
  }

  async function preview(issue) {
    if (["done", "closed", "cancelled"].includes(issue.status_category)) return;
    let waits;
    let runs;
    const now = new Date();
    for (const [key, raw] of Object.entries(issue.metadata ?? {})) {
      if (!key.startsWith("doop_draft_")) continue;
      try {
        const prototype = JSON.parse(raw);
        const context = { issue: issue.id, owner, prototype, now, host: process.env.MULTICA_DOOP_HOST };
        const draft = ownerNotices(context);
        if (!draft.length) continue;
        await recordNotices(directory, draft);
        waits ??= read("wakeup", "list", issue.id);
        const wait = findReviewWait(prototype, waits);
        if (!wait?.filter_task_id) continue;
        runs ??= read("runs", issue.id);
        const run = runs.find(task => task.id === wait.filter_task_id);
        const interrupted = ownerNotices({ ...context, wait, run, runs })
          .filter(notice => notice.kind === "review-interrupted");
        if (interrupted.length) await recordNotices(directory, interrupted);
      } catch (error) {
        console.error(`Cannot preview notices for ${issue.id} (${key}): ${error.message}`);
        process.exitCode = 1;
      }
    }
  }

  const fields = "id,metadata,status_category";
  if (issueRef !== "--all") {
    await preview(read("get", issueRef, "--fields", fields));
    return;
  }
  for (let offset = 0; ; offset += 100) {
    const page = read("list", "--metadata", "doop_notice=true", "--limit", "100",
      "--offset", String(offset), "--fields", fields);
    for (const issue of page.issues) {
      try {
        await preview(issue);
      } catch (error) {
        console.error(`Cannot preview notices for ${issue.id}: ${error.message}`);
        process.exitCode = 1;
      }
    }
    if (!page.has_more) break;
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) await main();
