import { errorCode } from "../api/errors";

export const audienceConfirmationCode = "audience_confirmation_required";

export async function retryWithAudienceConfirmation<T extends object, R>(
  patch: T,
  send: (patch: T & { confirm_audience_expansion?: boolean }) => Promise<R>,
): Promise<R> {
  try {
    return await send(patch);
  } catch (error) {
    if (!(error instanceof Error) || errorCode(error) !== audienceConfirmationCode || !window.confirm(error.message)) {
      throw error;
    }
    return send({ ...patch, confirm_audience_expansion: true });
  }
}
