import { getI18n } from "react-i18next";
import { errorCode } from "../api/errors";
import type { BatchUpdateIssuesResponse } from "../types";

export const audienceConfirmationCode = "audience_confirmation_required";
const repositoryConfirmationCode = "project_repository_confirmation_required";

type MoveConfirmation = { confirm_audience_expansion?: true; confirm_repository_loss?: true };

export function confirmAudience(key: "confirm_move" | "release_archived_autopilots"): boolean {
  const i18n = getI18n();
  const message = i18n?.getResource(i18n.resolvedLanguage ?? i18n.language, "projects", `access.${key}`);
  return typeof message === "string" && window.confirm(message);
}

export async function retryWithAudienceConfirmation<T extends object, R>(
  patch: T,
  send: (patch: T & MoveConfirmation) => Promise<R>,
): Promise<R> {
  const sendWithRepositoryConfirmation = async (update: T & MoveConfirmation) => {
    try {
      return await send(update);
    } catch (error) {
      if (errorCode(error) !== repositoryConfirmationCode ||
          !(error instanceof Error) || !window.confirm(error.message)) throw error;
      return send({ ...update, confirm_repository_loss: true });
    }
  };
  try {
    return await sendWithRepositoryConfirmation(patch);
  } catch (error) {
    if (errorCode(error) !== audienceConfirmationCode || !confirmAudience("confirm_move")) throw error;
    return sendWithRepositoryConfirmation({ ...patch, confirm_audience_expansion: true });
  }
}

export async function retryBatchAudienceConfirmation(
  ids: string[],
  send: (ids: string[], confirmation?: MoveConfirmation) => Promise<BatchUpdateIssuesResponse>,
): Promise<BatchUpdateIssuesResponse> {
  const retryRepositories = async (result: BatchUpdateIssuesResponse, confirmation?: MoveConfirmation) => {
    const pending = result.results?.filter((item) => item.code === repositoryConfirmationCode);
    if (!pending?.length) return result;
    const messages = [...new Set(pending.map((item) => item.message))].join("\n");
    if (!window.confirm(messages)) return result;
    const confirmed = await send(pending.map((item) => item.issue_id), {
      ...confirmation,
      confirm_repository_loss: true,
    });
    return mergeBatchResults(result, confirmed);
  };
  const result = await send(ids);
  const pending = result.results?.filter((item) => item.code === audienceConfirmationCode);
  if (!pending?.length || !confirmAudience("confirm_move")) return retryRepositories(result);
  const confirmation = { confirm_audience_expansion: true } as const;
  const confirmed = await send(pending.map((item) => item.issue_id), confirmation);
  const retried = await retryRepositories(confirmed, confirmation);
  const firstPass = await retryRepositories(result);
  return mergeBatchResults(firstPass, retried);
}

function mergeBatchResults(result: BatchUpdateIssuesResponse, confirmed: BatchUpdateIssuesResponse): BatchUpdateIssuesResponse {
  const retried = new Map(confirmed.results?.map((item) => [item.issue_id, item]));
  return {
    updated: result.updated + confirmed.updated,
    unconfirmed: result.unconfirmed || confirmed.unconfirmed,
    results: result.results?.map((item) => retried.get(item.issue_id) ?? item),
  };
}
