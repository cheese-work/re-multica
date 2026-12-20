import type { Metadata } from "next";
import { pageMetadata } from "@/features/landing/utils/page-metadata";
import { ChangelogPageClient } from "@/features/landing/components/changelog-page-client";
import { FORK_CHANGELOG_FILE, ForkChangelog, readForkChangelog } from "@/features/landing/components/fork-changelog";

export function generateMetadata(): Promise<Metadata> {
  return pageMetadata("changelog", "/changelog");
}

export default async function ChangelogPage() {
  const log = await readForkChangelog(FORK_CHANGELOG_FILE);
  return <ChangelogPageClient fork={<ForkChangelog log={log} />} />;
}
