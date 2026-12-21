import { execFileSync } from "node:child_process";
import { pathToFileURL } from "node:url";

function stableVersion(tag) {
  if (!/^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/.test(tag)) {
    throw new Error(`Expected a stable vX.Y.Z tag, got ${tag}`);
  }
  return tag.slice(1).split(".").map(BigInt);
}

export function isNewer(tag, latestTag) {
  const target = stableVersion(tag);
  if (latestTag === null) return true;
  const latest = stableVersion(latestTag);
  for (let i = 0; i < target.length; i++) {
    if (target[i] !== latest[i]) return target[i] > latest[i];
  }
  return false;
}

export async function validateRelease(tag, release, assets) {
  stableVersion(tag);
  if (release.tag_name !== tag || release.draft || release.prerelease) {
    throw new Error("Promotion requires the matching published stable release");
  }
  const version = tag.slice(1);
  const uploaded = new Map(assets.filter((asset) =>
    asset.state === "uploaded" && Number.isSafeInteger(asset.size) && asset.size > 0,
  ).map((asset) => [asset.name, asset]));
  // This fork ships CLI archives only (RC-251); they and checksums gate promotion.
  const problems = [];
  // Both naming schemes are consumed by shipped CLI clients/installers.
  for (const os of ["darwin", "linux", "windows"]) {
    for (const arch of ["amd64", "arm64"]) {
      const ext = os === "windows" ? "zip" : "tar.gz";
      for (const name of [`multica_${os}_${arch}.${ext}`, `multica-cli-${version}-${os}-${arch}.${ext}`]) {
        if (!uploaded.has(name)) problems.push(`Missing ${name}`);
      }
    }
  }
  if (!uploaded.has("checksums.txt")) problems.push("Missing checksums.txt");
  return problems;
}

// All callers run in the workflow's single stable-channel concurrency group.
// Missing uploads are a normal waiting state; malformed API/auth responses fail.
export async function promoteRelease({ tag, getRelease, getAssets, getLatest, promote }) {
  stableVersion(tag);
  const release = await getRelease(tag);
  const problems = await validateRelease(tag, release, await getAssets(release.id));
  if (problems.length) return { status: "waiting", problems };
  // Read Latest immediately before writing it, inside the serialized job.
  const latest = await getLatest();
  if (!isNewer(tag, latest)) return { status: "skipped", latest };
  await promote(tag);
  return { status: "promoted" };
}

function gh(args) {
  return execFileSync("gh", args, { encoding: "utf8", timeout: 60_000, maxBuffer: 8 * 1024 * 1024 });
}

export async function main() {
  const tag = process.env.RELEASE_TAG;
  stableVersion(tag);
  const repo = process.env.GH_REPO;
  if (repo !== "multica-ai/multica") throw new Error("GH_REPO must be multica-ai/multica");
  const api = (path) => JSON.parse(gh(["api", `repos/${repo}/${path}`]));
  const result = await promoteRelease({
    tag,
    getRelease: (tag) => api(`releases/tags/${encodeURIComponent(tag)}`),
    getAssets: (id) => JSON.parse(gh(["api", `repos/${repo}/releases/${id}/assets?per_page=100`, "--paginate", "--slurp"])).flat(),
    getLatest: () => {
      try { return api("releases/latest").tag_name; }
      catch (error) {
        if (/\(HTTP 404\)/.test(String(error.stderr))) return null;
        throw error;
      }
    },
    promote: (tag) => gh(["release", "edit", tag, "--repo", repo, "--latest"]),
  });
  console.log(JSON.stringify(result, null, 2));
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main().catch((error) => { console.error(error.message); process.exitCode = 1; });
}
