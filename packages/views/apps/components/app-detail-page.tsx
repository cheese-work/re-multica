"use client";

import { useQuery } from "@tanstack/react-query";
import { AlertCircle, Plug } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { Skeleton } from "@multica/ui/components/ui/skeleton";
import { useWorkspaceId } from "@multica/core/hooks";
import { useWorkspacePaths } from "@multica/core/paths";
import { appCatalogOptions, appsOverviewOptions } from "@multica/core/connected-apps";
import { ComposioToolkitLogo } from "../../common/composio-toolkit-logo";
import { useAppsAvailable } from "../../common/use-apps-available";
import { CollectionPageState } from "../../layout/collection-page";
import { OBJECT_PAGE_BODY, ObjectIdentity, ObjectPage } from "../../layout/object-page";
import { formatExactTime, formattableTimeZone } from "../../common/relative-time";
import { useViewingTimezone } from "../../common/use-viewing-timezone";
import { useLocale, useT } from "../../i18n";
import { useAppCategoryLabel } from "../hooks/use-app-category-label";
import { useAppConnectReturn } from "../hooks/use-app-connect-return";
import { AppAccountsSection } from "./app-accounts-card";
import { AppActivityCard } from "./app-activity-card";
import { AppAgentsCard } from "./app-agents-card";
import { AppCapabilitiesCard } from "./app-capabilities-card";
import { AppProjectLink } from "./app-project-link";

import { GA4_NAME, GA4_SLUG, GA4Setup } from "./ga4-setup";

const LAYOUT_ID = "multica_app_detail_layout";

/** One app: its accounts, which agents use it and as whom, and what they did. */
export function AppDetailPage({ toolkitSlug }: { toolkitSlug: string }) {
  const { t } = useT("settings");
  const { t: tl } = useT("layout");
  const locale = useLocale();
  const timeZone = useViewingTimezone();
  const wsId = useWorkspaceId();
  const paths = useWorkspacePaths();
  const available = useAppsAvailable(wsId);
  const overview = useQuery({ ...appsOverviewOptions(wsId), enabled: available === true });
  const catalog = useQuery({ ...appCatalogOptions(wsId), enabled: available === true });
  const categoryLabel = useAppCategoryLabel();
  useAppConnectReturn();

  const isGA4 = toolkitSlug === GA4_SLUG;
  const entry = catalog.data?.apps.find((a) => a.slug === toolkitSlug);
  const name = isGA4 ? GA4_NAME : entry?.name ?? toolkitSlug;
  const listSegment = { href: paths.apps(), label: tl(($) => $.nav.apps) };
  const leaf = overview.data || catalog.data
    ? <span className="truncate text-foreground">{name}</span>
    : <Skeleton className="h-4 w-32" />;

  if (!available) {
    return (
      <ObjectPage type="app" layoutId={LAYOUT_ID} segments={[listSegment]} leaf={leaf}>
        <CollectionPageState
          icon={Plug}
          title={isGA4 && available === false ? t(($) => $.ga4.unavailable) : available === undefined
            ? t(($) => $.connected_apps.loading)
            : t(($) => $.connected_apps.hub.unavailable)}
        />
      </ObjectPage>
    );
  }

  if (overview.isError) {
    return (
      <ObjectPage type="app" layoutId={LAYOUT_ID} segments={[listSegment]} leaf={leaf}>
        <CollectionPageState
          role="alert"
          tone="destructive"
          icon={AlertCircle}
          title={t(($) => $.connected_apps.load_failed)}
          actions={
            <Button variant="outline" size="sm" onClick={() => overview.refetch()}>
              {t(($) => $.connected_apps.hub.retry)}
            </Button>
          }
        />
      </ObjectPage>
    );
  }

  const data = overview.data;
  const lastRead = data?.team.find((account) => account.toolkit_slug === toolkitSlug && account.status === "active")?.last_successful_read_at;
  const teamOnly = entry?.team_only || data?.team_only_toolkits?.includes(toolkitSlug) ||
    data?.agent_apps.some((app) => app.toolkit_slug === toolkitSlug && app.team_only);
  const showPersonal = !teamOnly && (!!entry || (catalog.isError && !!data?.team_only_toolkits) ||
    !!data?.personal.some((account) => account.toolkit_slug === toolkitSlug));
  return (
    <ObjectPage
      type="app"
      layoutId={LAYOUT_ID}
      segments={[listSegment]}
      leaf={leaf}
      panel={
        !isGA4 && data && !catalog.isPending && !entry?.server_configured && !entry?.project_linkable
          ? <AppCapabilitiesCard slug={toolkitSlug} /> : undefined
      }
    >
      <div className={OBJECT_PAGE_BODY}>
        <ObjectIdentity
          media={
            <ComposioToolkitLogo
              slug={toolkitSlug}
              name={name}
              fallbackLogo={entry?.logo}
              className="size-12 rounded-xl"
            />
          }
          title={name}
          description={categoryLabel.entry(entry)}
        />
        {entry?.server_configured && (
          <p className="text-body text-muted-foreground">
            {t(($) => $.connected_apps.connector_last_read)}{" "}
            {lastRead
              ? <time dateTime={lastRead}>{formatExactTime(lastRead, locale, formattableTimeZone(timeZone))}</time>
              : t(($) => $.connected_apps.connector_no_read)}
          </p>
        )}
        {data && isGA4 ? (
          <GA4Setup key={wsId} wsId={wsId} email={data.ga4_viewer_email}
            canConnect={!!data.can_connect_team_apps} refresh={() => void overview.refetch()} />
        ) : data ? (
          <>
            {data.can_manage && entry?.project_linkable && <AppProjectLink key={toolkitSlug} slug={toolkitSlug} />}
            {!catalog.isPending && (
              <>
                <AppAccountsSection slug={toolkitSlug} name={name} logo={entry?.logo} overview={data} showPersonal={showPersonal} />
                <AppAgentsCard slug={toolkitSlug} name={name} entry={entry} overview={data} />
              </>
            )}
            <AppActivityCard slug={toolkitSlug} name={name} canManage={data.can_manage} />
          </>
        ) : (
          <p className="text-body text-muted-foreground">{t(($) => $.connected_apps.loading)}</p>
        )}
      </div>
    </ObjectPage>
  );
}
