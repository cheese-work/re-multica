import { CancelledError } from "@tanstack/react-query";
import { z } from "zod";
import { ApiError, errorCode } from "../api/errors";
import { useModalStore } from "../modals";
import type { BatchUpdateIssuesResponse, UpdateIssueRequest } from "../types";

const requiredCode = "cancel_runs_choice_required";
type RunAction = NonNullable<UpdateIssueRequest["cancel_runs"]>;

function askRunAction(count: number): Promise<RunAction | undefined> {
  return new Promise((resolve) => {
    const data = { count, choose: resolve };
    const unsubscribe = useModalStore.subscribe((state) => {
      if (state.data === data) return;
      unsubscribe();
      resolve(undefined);
    });
    useModalStore.getState().open("issue-cancel-runs", data);
  });
}

export async function withCancelRunsChoice<T>(
  send: (action?: RunAction) => Promise<T>,
): Promise<T> {
  try {
    return await send();
  } catch (error) {
    if (!(error instanceof ApiError) || errorCode(error) !== requiredCode) throw error;
    const body = z.object({ run_ids: z.array(z.string()).min(1) }).safeParse(error.body);
    if (!body.success) throw error;
    const action = await askRunAction(body.data.run_ids.length);
    if (!action) throw new CancelledError({ silent: true });
    return send(action);
  }
}

export async function withBatchCancelRunsChoice(
  ids: string[],
  send: (ids: string[], action?: RunAction) => Promise<BatchUpdateIssuesResponse>,
): Promise<BatchUpdateIssuesResponse> {
  const result = await send(ids);
  const pending = result.results?.filter((item) => item.code === requiredCode && item.run_ids?.length);
  if (!pending?.length) return result;
  const action = await askRunAction(new Set(pending.flatMap((item) => item.run_ids ?? [])).size);
  if (!action) return result;
  const retry = await send(pending.map((item) => item.issue_id), action);
  const retried = new Map(retry.results?.map((item) => [item.issue_id, item]));
  return {
    updated: result.updated + retry.updated,
    unconfirmed: retry.unconfirmed,
    results: result.results?.map((item) => retried.get(item.issue_id) ?? item),
  };
}
