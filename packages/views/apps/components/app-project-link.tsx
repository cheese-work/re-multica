"use client";

import { useId, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useWorkspaceId } from "@multica/core/hooks";
import { projectListOptions } from "@multica/core/projects";
import { Button } from "@multica/ui/components/ui/button";
import { ObjectSection, ObjectSectionCard } from "../../layout/object-page";
import { useT } from "../../i18n";

export function AppProjectLink({ slug }: { slug: string }) {
  const { t } = useT("settings");
  const { t: projectsT } = useT("projects");
  const wsId = useWorkspaceId();
  const selectId = useId();
  const [selected, setSelected] = useState("");
  const client = useQueryClient();
  const queryKey = ["connector-project", wsId, slug] as const;
  const link = useQuery({ queryKey, queryFn: () => api.getConnectorProject(wsId, slug), retry: false });
  const projects = useQuery(projectListOptions(wsId));
  const change = useMutation({
    mutationFn: ({ id, linked }: { id: string; linked: boolean }) => api.setConnectorProject(wsId, slug, id, linked),
    onSuccess: () => setSelected(""),
    onSettled: () => client.invalidateQueries({ queryKey }),
  });
  const linked = link.data?.project_id;
  const current = projects.data?.find((project) => project.id === linked);
  const choices = projects.data?.filter((project) => !project.archived_at) ?? [];
  const error = link.isError || projects.isError || change.isError || (linked && projects.isSuccess && !current);

  return (
    <ObjectSection title={t(($) => $.connected_apps.app_page.project_access)}>
      <ObjectSectionCard>
        <div className="min-w-0 space-y-3 p-3">
          <p className="text-body text-muted-foreground">{t(($) => $.connected_apps.app_page.project_access_hint)}</p>
          {error && <p role="alert" className="text-body text-destructive">{t(($) => $.connected_apps.app_page.project_error)}</p>}
          {(link.isPending || projects.isPending) && <p className="text-body">{t(($) => $.connected_apps.loading)}</p>}
          {link.isSuccess && projects.isSuccess && (
            <div className="flex flex-wrap items-center gap-2">
              {current ? (
                <span className="min-w-0 flex-1 break-words text-body font-medium">{current.title}</span>
              ) : !linked ? (
                <>
                  <label className="sr-only" htmlFor={selectId}>{projectsT(($) => $.chip.fallback_label)}</label>
                  <select id={selectId} className="h-8 min-w-0 flex-1 rounded-md border bg-background px-2 text-body"
                    value={selected} disabled={change.isPending} onChange={(event) => setSelected(event.target.value)}>
                    <option value="">{projectsT(($) => $.picker.no_project)}</option>
                    {choices.map((project) => <option key={project.id} value={project.id}>{project.title}</option>)}
                  </select>
                </>
              ) : null}
              {(!linked || current) && (
                <Button size="sm" variant={linked ? "outline" : "default"}
                  disabled={change.isPending || (!current && !choices.some((project) => project.id === selected))}
                  onClick={() => change.mutate({ id: current?.id ?? selected, linked: !linked })}>
                  {linked ? t(($) => $.connected_apps.app_page.project_unlink) : t(($) => $.connected_apps.app_page.project_link)}
                </Button>
              )}
            </div>
          )}
        </div>
      </ObjectSectionCard>
    </ObjectSection>
  );
}
