import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const tolerance = 24;
const identity = ({ role, name }) => JSON.stringify([role, name]);

function displacement(a, b) {
  const vertical = a.bottomOffset !== undefined && b.bottomOffset !== undefined
    ? Math.abs(a.bottomOffset - b.bottomOffset)
    : Math.abs(a.y - b.y);
  return Math.max(Math.abs(a.x - b.x), vertical);
}

function retainsSize(a, b) {
  return b.width >= a.width / 2 && b.height >= a.height / 2;
}

function retainsText(a, b) {
  return a.textClipped || !b.textClipped;
}

function samePlacement(a, b) {
  return displacement(a, b) <= tolerance && retainsSize(a, b);
}

/** Find an in-place match for as many occurrences as possible. */
function matchOccurrences(expected, actual, placed = samePlacement) {
  const assigned = new Map();
  function assign(element, visited) {
    for (const candidate of actual) {
      if (visited.has(candidate) || !placed(element, candidate)) continue;
      visited.add(candidate);
      if (assigned.has(candidate) && !assign(assigned.get(candidate), visited)) continue;
      assigned.set(candidate, element);
      return true;
    }
    return false;
  }
  for (const element of expected) assign(element, new Set());
  const missing = Math.max(0, expected.length - actual.length);
  return { moved: expected.length - assigned.size - missing, missing };
}

function byIdentity(elements) {
  const groups = new Map();
  for (const element of elements) {
    const key = identity(element);
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(element);
  }
  return groups;
}

/** Report regressions relative to upstream. Extra controls and screens are allowed. */
export function compareCaptures(base, head) {
  const findings = [];
  for (const [screen, upstream] of Object.entries(base)) {
    if (!Object.hasOwn(head, screen)) {
      findings.push({ screen, kind: "capture missing" });
      continue;
    }
    const fork = byIdentity(head[screen]);
    for (const [key, expected] of byIdentity(upstream)) {
      const { role, name } = expected[0];
      const actual = fork.get(key) ?? [];
      const counts = matchOccurrences(expected, actual);
      const intact = matchOccurrences(expected, actual, (a, b) => samePlacement(a, b) && retainsText(a, b));
      counts.clipped = intact.moved - counts.moved;
      for (const [kind, count] of Object.entries(counts)) {
        for (let i = 0; i < count; i += 1) findings.push({ screen, kind, role, name });
      }
    }
  }
  return findings;
}

function escapeHtml(value) {
  return String(value).replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;");
}

function approvedExceptions(repoRoot) {
  const config = JSON.parse(readFileSync(join(repoRoot, "e2e/fixtures/upstream-ui-baseline.json"), "utf8"));
  for (const exception of config.exceptions) {
    const { feature, design, kind } = exception;
    if (!/^[a-z0-9-]+\.md$/.test(feature) || !/^https:\/\//.test(design) || !["missing", "moved"].includes(kind)) {
      throw new Error("Each UI exception needs a finding kind, fork-feature file and HTTPS design link");
    }
    const { offset, replacement } = exception;
    if (offset !== undefined &&
        (kind !== "moved" || !Array.isArray(offset) || offset.length !== 2 || !offset.every(Number.isFinite))) {
      throw new Error("A moved UI exception offset needs two finite coordinates");
    }
    if (replacement !== undefined && (kind !== "missing" || typeof replacement !== "string" || !replacement)) {
      throw new Error("A replacement name needs a missing UI exception");
    }
    const source = readFileSync(join(repoRoot, "fork-features", feature), "utf8");
    if (!source.includes(`](${design})`)) throw new Error(`Approved design missing from ${feature}`);
  }
  return config.exceptions;
}

function matchesApprovedLayout({ role, name, offset, replacement }, upstream, fork) {
  if (!offset && !replacement) return true;
  const expected = upstream.filter((control) => control.role === role && control.name === name);
  if (replacement) {
    return expected.length === 1 && fork.some((control) => (
      control.role === role && control.name === replacement && samePlacement(expected[0], control) &&
      retainsText(expected[0], control)
    ));
  }
  const actual = fork.filter((control) => control.role === role && control.name === name);
  const [dx, dy] = offset;
  const shifted = (a, b) => samePlacement(a, b) || (
    Math.abs(b.x - a.x - dx) <= 2 && Math.abs(b.y - a.y - dy) <= 2 && retainsSize(a, b) && retainsText(a, b)
  );
  return matchOccurrences(expected, actual, shifted).moved < matchOccurrences(expected, actual).moved;
}

export function publishUiReport(outDir, base, head, repoRoot) {
  const upstream = base.captures ?? {};
  const fork = head.captures ?? {};
  const exceptions = approvedExceptions(repoRoot);
  const results = compareCaptures(upstream, fork).map((finding) => {
    const index = exceptions.findIndex((exception) => (
      exception.screen === finding.screen && exception.role === finding.role &&
      exception.name === finding.name && exception.kind === finding.kind &&
      matchesApprovedLayout(exception, upstream[finding.screen], fork[finding.screen])
    ));
    return { ...finding, approved: index < 0 ? undefined : exceptions.splice(index, 1)[0] };
  });
  const findings = results.filter(({ approved }) => !approved);
  const screens = new Set([...Object.keys(upstream), ...Object.keys(fork)]);
  const image = (side, screen, captures) => Object.hasOwn(captures, screen)
    ? `<img loading="lazy" src="${side}/${escapeHtml(screen)}.png" alt="${side} ${escapeHtml(screen)}">`
    : "<p>Capture unavailable</p>";
  const rows = [...screens].map((screen) => {
    const details = results.filter((result) => result.screen === screen).map(({ kind, role, name, approved }) =>
      `<li>${escapeHtml([kind, role, name].filter(Boolean).join(" "))}${approved ? " (approved)" : ""}</li>`,
    ).join("");
    return `<section><h2>${escapeHtml(screen)}</h2><div class="pair">
      <figure><figcaption>Upstream</figcaption>${image("base", screen, upstream)}</figure>
      <figure><figcaption>Fork</figcaption>${image("head", screen, fork)}</figure>
    </div>${details ? `<ul>${details}</ul>` : ""}</section>`;
  });
  writeFileSync(join(outDir, "index.html"), `<!doctype html><html lang="en"><meta charset="utf-8">
    <meta name="viewport" content="width=device-width"><title>Upstream UI comparison</title>
    <style>body{font:16px system-ui;margin:24px}.pair{display:grid;grid-template-columns:1fr 1fr;gap:12px}
    figure{margin:0;min-width:0}img{max-width:100%;border:1px solid #bbb}section{margin-block:2rem}</style>
    <h1>Upstream UI comparison</h1><p>Upstream ${escapeHtml(base.sha)} · Fork ${escapeHtml(head.sha)}</p>
    ${rows.join("\n")}</html>`);
  const summary = [
    "## Upstream UI comparison",
    "",
    `- Upstream \`${base.sha}\` · ${base.status} · ${base.capture_cached ? "cached" : "captured"}`,
    `- Fork \`${head.sha}\` · ${head.status}`,
    `- ${findings.length} unapproved findings · ${results.length - findings.length} approved findings`,
    "- Open index.html in the artifact for side-by-side screenshots and findings.",
    ...[...(base.invalid ?? []), ...(head.invalid ?? [])].map((reason) => `- Capture error: ${reason}`),
  ].join("\n");
  writeFileSync(join(outDir, "findings.json"), JSON.stringify(results, null, 2));
  return { findings, summary };
}
