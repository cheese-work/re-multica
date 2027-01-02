import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import { pathToFileURL } from "node:url";

// Register the product source for each approved screen alongside its design.
const screens = {
  "rc-27": [
    /^packages\/views\/projects\/components\/(?:project-(?:detail|overview|resources-section|workbench(?:-overview)?)|repo-status)\.tsx$/,
    /^packages\/views\/(?:settings\/components\/repo-project|modals\/create-project)\.tsx$/,
  ],
  "one-app": [
    /^packages\/views\/projects\/components\/(?:one-app|project-access)\.tsx$/,
    /^packages\/views\/settings\/components\/(?:workspace-stop-section|agent-runs-section|dispatch-pause-fields)\.tsx$/,
  ],
  "approval-waiting-remind": [/\/config-approval-card\.tsx$/],
  "google-analytics": [/^packages\/views\/apps\/components\/apps-page\.tsx$/],
  rc84: [/\/(?:comment-card|issue-activity|stale-context-banner)\.tsx$/],
  "rc-630-add-machine": [/\/remote-runtime-dialog\.tsx$/],
  "rc-1310": [/\/machine-drain\.tsx$/],
  "runtimes-machines": [/\/(?:runtimes-page|runtime-list|runtime-detail|runtime-picker)\.tsx$/],
  rc719: [/\/(?:agents-page|agent-detail|run-timeline)\.tsx?$/],
};

export function missingVisualEvidence(files, body, repository) {
  const visibleBody = body.replace(/<!--[\s\S]*?-->/g, "");
  const images = Array.from(visibleBody.matchAll(/!\[[^\]\n]*\]\((https:\/\/[^\s)]+)\)/g), ([, url]) => url);
  const rawPrefix = `https://raw.githubusercontent.com/${repository}/`;
  const screenshot = images.some((url) =>
    /^https:\/\/(?:github\.com\/user-attachments\/assets\/|user-images\.githubusercontent\.com\/)[\w./%-]+$/i.test(url)
    || (url.startsWith(rawPrefix)
      && /^[a-f0-9]{40}\/(?:[\w.-]+\/)*[\w.-]+\.(?:png|jpe?g|webp|gif)$/i.test(url.slice(rawPrefix.length))),
  );
  const prefix = `https://github.com/${repository}/blob/`;
  const designs = Array.from(visibleBody.matchAll(/\[[^\]\n]+\]\((https:\/\/[^\s)]+)\)/g), ([, url]) => {
    if (!url.startsWith(prefix)) return "";
    return url.slice(prefix.length).match(/\/((?:design\/[\w-]+\/approved\/[\w./%-]+)\.(?:html|md))(?:#.*)?$/)?.[1] ?? "";
  });

  return Object.entries(screens).flatMap(([name, patterns]) => {
    if (!files.some((file) => patterns.some((pattern) => pattern.test(file)))) return [];
    const approved = designs.some((path) =>
      path.startsWith(`design/${name}/approved/`) && !path.endsWith("/README.md")
      && !path.split("/").includes("..") && existsSync(path),
    );
    if (approved && screenshot) return [];
    return [`Attach a running-app screenshot and link to the approved screen in design/${name}/approved/.`];
  });
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  // The PR merge checkout includes its first parent at fetch depth 2.
  const files = execFileSync("git", ["diff", "--name-only", "-z", "HEAD^1", "HEAD", "--"], {
    encoding: "utf8",
  }).split("\0");
  const errors = missingVisualEvidence(files, process.env.PR_BODY ?? "", process.env.REPOSITORY);
  for (const error of errors) console.error(error);
  if (errors.length > 0) process.exitCode = 1;
}
