import type { Metadata } from "next";
import { pageMetadata } from "@/features/landing/utils/page-metadata";
import { ChangelogPageClient } from "@/features/landing/components/changelog-page-client";
import { ForkChangelog, parseForkChangelog } from "@/features/landing/components/fork-changelog";

export function generateMetadata(): Promise<Metadata> {
  return pageMetadata("changelog", "/changelog");
}

export default function ChangelogPage() {
  const log = parseForkChangelog(process.env.FORK_CHANGELOG);
  return <ChangelogPageClient fork={<ForkChangelog log={log} />} />;
}
