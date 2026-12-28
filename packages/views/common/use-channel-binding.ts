import { useState } from "react";
import { useAuthStore } from "@multica/core/auth";

type Result =
  | { kind: "redeeming" }
  | { kind: "done" }
  | { kind: "error"; reason: string };

type Attempt = {
  token: string;
  userId: string;
  result: Result;
};

export function useChannelBinding(
  token: string | null,
  redeem: (token: string) => Promise<unknown>,
  failureReason: (error: unknown) => string,
) {
  const userId = useAuthStore((s) => s.user?.id);
  const isAuthLoading = useAuthStore((s) => s.isLoading);
  const [attempt, setAttempt] = useState<Attempt | null>(null);

  const currentAttempt = attempt?.token === token && attempt.userId === userId ? attempt : null;
  if (attempt && !currentAttempt) setAttempt(null);

  async function confirm() {
    if (!token || !userId || isAuthLoading || currentAttempt) return;

    const pending: Attempt = { token, userId, result: { kind: "redeeming" } };
    setAttempt(pending);
    let result: Result;
    try {
      await redeem(token);
      result = { kind: "done" };
    } catch (error) {
      result = { kind: "error", reason: failureReason(error) };
    }
    // A response for a previous link or session must not replace the current prompt.
    setAttempt((current) => (current === pending ? { ...pending, result } : current));
  }

  if (!token) return { state: { kind: "error", reason: "missing_token" } as const, confirm };
  if (isAuthLoading) return { state: { kind: "redeeming" } as const, confirm };
  if (!userId) return { state: { kind: "needs-auth" } as const, confirm };
  return { state: currentAttempt?.result ?? ({ kind: "confirm" } as const), confirm };
}
