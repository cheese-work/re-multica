"use client";

import { useState } from "react";
import { usePluginSurfaces } from "./plugin-modal-surface";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../i18n";
import { isDesktopShell } from "../platform/local-directory";
import { IssueSidebarSectionHeader } from "../issues/components/issue-sidebar-section";
import { PluginSurfaceFrame } from "./plugin-surface-frame";

/**
 * Renders every enabled `issue_panel` surface on an issue.
 *
 * Disabled installations are filtered here AND refused by the Action API — the
 * client filter is presentation, the server check is the control. A surface
 * left open in a stale tab stops working even though this component never
 * re-rendered.
 */
export function PluginPanelSection({ issueId }: { issueId: string }) {
  const { t } = useT("issues");
  const [open, setOpen] = useState(true);
  const platform = isDesktopShell() ? "desktop" : "web";
  const { wsId, surfaces: panels } = usePluginSurfaces("issue_panel", platform);
  if (panels.length === 0) return null;

  return (
    <section>
      <IssueSidebarSectionHeader title={t(($) => $.plugins.panels)} open={open} onOpenChange={setOpen} count={panels.length} />
      <div
        inert={!open}
        aria-hidden={!open}
        style={{ visibility: open ? "visible" : "hidden" }}
        className={cn(
          "grid transition-[grid-template-rows,opacity,visibility] duration-200 ease-ui-out motion-reduce:transition-none",
          open ? "grid-rows-[1fr] opacity-100" : "grid-rows-[0fr] opacity-0",
        )}
      >
        <div className="min-h-0 overflow-hidden">
          <div className="space-y-2 px-2">
            {panels.map(({ installation, surface }) => (
              <PluginSurfaceFrame
                key={`${installation.id}:${surface.key}`}
                wsId={wsId}
                installation={installation}
                surface={surface}
                issueId={issueId}
              />
            ))}
          </div>
        </div>
      </div>
    </section>
  );
}
