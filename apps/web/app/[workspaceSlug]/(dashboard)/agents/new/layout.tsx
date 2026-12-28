"use client";

import type { ReactNode } from "react";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useT } from "@multica/views/i18n";

export default function NewAgentLayout({ children }: { children: ReactNode }) {
  const workspace = useCurrentWorkspace();
  const { t } = useT("settings");
  if (workspace?.action_access?.create_agent === false) {
    return <p className="p-6 text-muted-foreground">{t(($) => $.page.admin_only)}</p>;
  }
  return children;
}
