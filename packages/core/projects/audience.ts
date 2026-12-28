import { getI18n } from "react-i18next";
import { errorCode } from "../api/errors";
import type { BatchUpdateIssuesResponse } from "../types";

export const audienceConfirmationCode = "audience_confirmation_required";

export function confirmAudience(key: "confirm_move" | "release_archived_autopilots"): boolean {
  const i18n = getI18n();
  const message = i18n?.getResource(i18n.resolvedLanguage ?? i18n.language, "projects", `access.${key}`);
  return typeof message === "string" && window.confirm(message);
}

export async function retryWithAudienceConfirmation<T extends object, R>(
  patch: T,
  send: (patch: T & { confirm_audience_expansion?: boolean }) => Promise<R>,
): Promise<R> {
  try {
    return await send(patch);
  } catch (error) {
    if (errorCode(error) !== audienceConfirmationCode || !confirmAudience("confirm_move")) throw error;
    return send({ ...patch, confirm_audience_expansion: true });
  }
}

export async function retryBatchAudienceConfirmation(
  ids: string[],
  send: (ids: string[], confirmed?: true) => Promise<BatchUpdateIssuesResponse>,
): Promise<BatchUpdateIssuesResponse> {
  const result = await send(ids);
  const pending = result.results?.filter((item) => item.code === audienceConfirmationCode);
  if (!pending?.length || !confirmAudience("confirm_move")) return result;
  const confirmed = await send(pending.map((item) => item.issue_id), true);
  const retried = new Map(confirmed.results?.map((item) => [item.issue_id, item]));
  return {
    updated: result.updated + confirmed.updated,
    unconfirmed: confirmed.unconfirmed,
    results: result.results?.map((item) => retried.get(item.issue_id) ?? item),
  };
}
