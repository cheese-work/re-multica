"use client";

import { use } from "react";
import { notFound } from "next/navigation";
import { useConfigStore } from "@multica/core/config";
import { PluginSurfaceFrame, usePluginSurfaces } from "@multica/views/plugins";

export default function WorkspacePluginPage({ params }: {
  params: Promise<{ installationId: string; surfaceKey: string }>;
}) {
  const { installationId, surfaceKey } = use(params);
  const configReady = useConfigStore((state) => state.configStatus === "ready");
  const { wsId, surfaces, pending, error } = usePluginSurfaces("workspace_page", "web");
  if (!configReady || !wsId || pending) return null;
  if (error) throw error;
  const target = surfaces.find(({ installation, surface }) => installation.id === installationId && surface.key === surfaceKey);
  if (!target) notFound();
  const { installation, surface } = target;
  return (
    <main className="min-w-0 flex-1 overflow-y-auto p-4">
      <h1 className="mb-4 text-title font-semibold">{surface.name}</h1>
      <PluginSurfaceFrame key={`${wsId}:${installation.id}:${surface.key}`} wsId={wsId} installation={installation} surface={surface} />
    </main>
  );
}
