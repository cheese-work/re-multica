"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, errorCode } from "@multica/core/api";
import { appsOverviewOptions } from "@multica/core/connected-apps";
import { useFeatureEnabled } from "@multica/core/config";
import { COMPOSIO_MCP_APPS_FLAG } from "@multica/core/feature-flags";

/** Undefined until the workspace's first Apps overview request settles. */
export function useAppsAvailable(wsId: string): boolean | undefined {
  const hasFlag = useFeatureEnabled(COMPOSIO_MCP_APPS_FLAG, false);
  const enabled = hasFlag && !!wsId;
  const client = useQueryClient();
  const overview = appsOverviewOptions(wsId);
  const availability = useQuery({
    queryKey: [...overview.queryKey, "availability"],
    enabled,
    staleTime: 5 * 60 * 1000,
    // Store the availability decision separately from the overview error so
    // refetching the overview cannot reset a settled decision to pending.
    queryFn: async () => {
      try {
        await client.fetchQuery(overview);
        return true;
      } catch (error) {
        if (error instanceof ApiError && error.status === 403) return false;
        return errorCode(error) !== "apps_not_configured";
      }
    },
  });
  return enabled ? availability.data : false;
}
