"use client";

import { useCallback } from "react";
import { useQuery } from "@tanstack/react-query";
import { issueTasksOptions } from "@multica/core/issues/queries";
import type { AgentTask } from "@multica/core/types";
import { Popover, PopoverContent, PopoverTrigger } from "@multica/ui/components/ui/popover";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";

const capitalize = (value: string) => value.charAt(0).toUpperCase() + value.slice(1);

/** `custom:<provider>:<model>` reads as `<model>`; other colons are part of the name. */
const shortModel = (model: string) => (model.startsWith("custom:") ? model.slice(model.lastIndexOf(":") + 1) : model);

/** The run's models, the one with the most output tokens first. */
function modelsOf(task: AgentTask): string[] {
  const output = new Map<string, number>();
  for (const row of task.usage ?? []) {
    if (row.model) output.set(row.model, (output.get(row.model) ?? 0) + row.output_tokens);
  }
  return [...output].sort((a, b) => b[1] - a[1]).map(([model]) => model);
}

/**
 * What produced an agent comment: run preset tier and model, with effort and
 * the full model ID on press. Renders nothing while the run is loading, is not
 * in this issue's list, is restricted, or recorded neither.
 */
export function RunLabel({ issueId, taskId }: { issueId: string; taskId: string }) {
  const { t } = useT("issues");
  const select = useCallback((tasks: AgentTask[]) => tasks.find((task) => task.id === taskId), [taskId]);
  const { data: task } = useQuery({ ...issueTasksOptions(issueId), select });
  if (!task || task.restricted) return null;

  const [model, ...others] = modelsOf(task);
  const tier = task.preset ? capitalize(task.preset.tier) : undefined;
  if (!tier && !model) return null;

  const rows: [label: string, value: string, mono?: boolean][] = [];
  if (tier) rows.push([t(($) => $.run_label.preset), tier]);
  if (model) rows.push([t(($) => $.run_label.model), shortModel(model), true]);
  if (others.length) rows.push([t(($) => $.run_label.also), others.map(shortModel).join(", "), true]);
  if (task.preset?.effort) rows.push([t(($) => $.run_label.effort), capitalize(task.preset.effort)]);
  if (model) rows.push([t(($) => $.run_label.model_id), model, true]);

  return (
    // In narrow comment cards the label gets a line clear of the header actions.
    <span data-run-label="" className="contents @max-[480px]/comment:order-last @max-[480px]/comment:block @max-[480px]/comment:basis-full @max-[480px]/comment:pl-8">
      <Popover>
        <PopoverTrigger
          className={cn(
            // The pseudo element gives the 22px chip a 44px press area.
            "relative inline-flex h-[22px] min-w-0 max-w-full cursor-pointer items-center gap-1 rounded-sm text-micro @max-[480px]/comment:after:top-0 after:absolute after:inset-x-0 after:-inset-y-[11px] hover:ring-1 hover:ring-border focus-visible:outline-2 focus-visible:outline-ring",
            tier && "bg-muted px-1.5",
          )}
          aria-label={t(($) => $.run_label.button, {
            label: [tier, model && shortModel(model)].filter(Boolean).join(", "),
          })}
        >
          {tier && <span className="font-medium text-foreground">{tier}</span>}
          {tier && model && <span aria-hidden="true" className="text-muted-foreground @max-[480px]/comment:hidden">·</span>}
          {model && (
            <span className={cn("max-w-[220px] truncate font-mono text-muted-foreground", tier && "@max-[480px]/comment:hidden")}>
              {shortModel(model)}
            </span>
          )}
        </PopoverTrigger>
        <PopoverContent align="start" className="w-[min(18.75rem,calc(100vw-2rem))] gap-2 text-caption">
          <span className="font-semibold">{t(($) => $.run_label.title)}</span>
          <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1">
            {rows.map(([label, value, mono]) => (
              <div key={label} className="contents">
                <dt className="text-muted-foreground">{label}</dt>
                <dd className={cn("break-all", mono && "font-mono text-micro")}>{value}</dd>
              </div>
            ))}
          </dl>
          {!task.preset && <p className="text-muted-foreground">{t(($) => $.run_label.no_preset)}</p>}
        </PopoverContent>
      </Popover>
    </span>
  );
}
