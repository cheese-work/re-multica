import { parseWithFallback } from "@multica/core/api/schema";
import { readVolumeReportSchema, type ReadVolumeReportDetails } from "@multica/core/api/schemas";
import { useWorkspacePaths } from "@multica/core/paths";
import { Button } from "@multica/ui/components/ui/button";
import { useT } from "../../i18n";
import { AppLink } from "../../navigation";

export function parseReadVolumeReport(raw: string | undefined) {
  if (!raw) return null;
  try {
    return parseWithFallback<ReadVolumeReportDetails | null>(JSON.parse(raw), readVolumeReportSchema, null, { endpoint: "inbox read-volume report" });
  } catch {
    return null;
  }
}

export function ReadVolumeReport({ report }: { report: NonNullable<ReturnType<typeof parseReadVolumeReport>> }) {
  const { t, i18n } = useT("inbox");
  const { t: tAgents } = useT("agents");
  const { t: tRuntimes } = useT("runtimes");
  const paths = useWorkspacePaths();
  const token = report.sign_in === "pat";
  const agent = report.sign_in === "task_token";
  const session = report.sign_in === "session_cookie" || report.sign_in === "session_bearer";
  const start = new Date(report.window_start);
  const end = new Date(start.getTime() + 300_000);
  const time = new Intl.DateTimeFormat(i18n.language, { hour: "numeric", minute: "2-digit", timeZoneName: "short" });
  const date = new Intl.DateTimeFormat(i18n.language, { dateStyle: "medium" });
  const count = new Intl.NumberFormat(i18n.language);
  const size = new Intl.NumberFormat(i18n.language, { style: "unit", unit: "megabyte", maximumFractionDigits: 1 });
  const unknown = tRuntimes(($) => $.mirror.status.unknown);
  const metric = (label: string, value: string) => (
    <div className="min-w-0">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="break-words font-semibold tabular-nums">{value}</dd>
    </div>
  );

  return (
    <div className="@container mt-4 max-w-3xl space-y-5 text-body">
      <p className="font-medium">{report.rule === "hard_limit" ? t(($) => $.read_volume.hard_limit) : t(($) => $.read_volume.sudden_spike)}</p>
      <section className="space-y-2 border-y py-4">
        <dl className="grid grid-cols-2 gap-3 @md:grid-cols-3">
          {metric(t(($) => $.read_volume.workspace_volume), size.format(report.bytes / 1e6))}
          {metric(t(($) => $.read_volume.workspace_reads), count.format(report.reads))}
          <div className="col-span-2 @md:col-span-1">
            {metric(t(($) => $.read_volume.window), time.formatRange(start, end))}
            <p className="text-muted-foreground">{date.format(start)}</p>
          </div>
        </dl>
        <p className="text-muted-foreground">{t(($) => $.read_volume.coverage, { time: time.format(new Date(report.alert_time)) })}</p>
      </section>
      <section className="space-y-2">
        <h3 className="font-semibold">{t(($) => $.read_volume.trigger)}</h3>
        <dl className="grid grid-cols-2 gap-3 @lg:grid-cols-4">
          <div className="min-w-0">
            <dt className="text-muted-foreground">{agent ? t(($) => $.read_volume.agent_owner) : t(($) => $.read_volume.reader)}</dt>
            <dd className="break-words"><strong>{report.reader_name}</strong><br />{report.reader_email}</dd>
          </div>
          {metric(t(($) => $.read_volume.sign_in), agent ? t(($) => $.read_volume.agent_run) : token ? tRuntimes(($) => $.qoder.connect.token) : session ? t(($) => $.read_volume.session) : report.sign_in === "mcp_oauth" ? "MCP OAuth" : unknown)}
          {token && metric(t(($) => $.read_volume.token_name), report.token_name ?? unknown)}
          {report.agent_name && metric(tAgents(($) => $.columns.agent), report.agent_name)}
          {report.task_id && metric(tAgents(($) => $.held_runs.untitled), report.task_id)}
          {report.issue_key && metric(t(($) => $.filters.section_issue), report.issue_key)}
          {metric(t(($) => $.read_volume.client), [report.client === "cli" ? "CLI" : report.client, report.client_version].filter(Boolean).join(" ") || unknown)}
        </dl>
      </section>
      <section className="space-y-2">
        <h3 className="font-semibold">{t(($) => $.read_volume.top_routes)}</h3>
        {report.routes.length ? (
          <>
            <p className="text-muted-foreground">{t(($) => $.read_volume.route_coverage)}</p>
            <table className="w-full table-fixed text-start tabular-nums">
              <thead><tr className="border-b">
                <th scope="col" className="w-1/2 py-2 text-start">{t(($) => $.read_volume.route)}</th>
                <th scope="col" className="py-2 text-end">{t(($) => $.read_volume.volume)}</th>
                <th scope="col" className="py-2 text-end">{tAgents(($) => $.transcript.tool_kind_read)}</th>
              </tr></thead>
              <tbody>{report.routes.map((route) => (
                <tr key={route.template} className="border-b">
                  <th scope="row" className="py-2 pe-2 text-start font-normal [overflow-wrap:anywhere]">
                    <code>{route.template}</code>
                    <div aria-hidden="true" className="mt-1 hidden h-1 bg-primary/30 @md:block" style={{ width: `${100 * route.bytes / (report.routes[0]?.bytes || 1)}%` }} />
                  </th>
                  <td className="py-2 text-end">{size.format(route.bytes / 1e6)}</td>
                  <td className="py-2 text-end">{count.format(route.reads)}</td>
                </tr>
              ))}</tbody>
            </table>
          </>
        ) : <p className="text-muted-foreground">{t(($) => $.read_volume.no_routes)}</p>}
      </section>
      {(token || session || agent) && (
        <div className="space-y-3 rounded-md border bg-muted p-3">
          {token ? (
            <p>{report.viewer_is_reader ? t(($) => $.read_volume.token_self) : t(($) => $.read_volume.token_for_other_viewer)}</p>
          ) : session ? (
            <p>{report.viewer_is_reader ? t(($) => $.read_volume.session_self) : t(($) => $.read_volume.session_for_other_viewer, { reader: report.reader_name })}</p>
          ) : report.issue_key && report.task_id ? (
            <p>{t(($) => $.read_volume.run_issue, { issue: report.issue_key, run: report.task_id })}</p>
          ) : (
            <p>{report.task_id ? t(($) => $.read_volume.run_no_issue) : t(($) => $.read_volume.run_hidden)}</p>
          )}
          {token && report.viewer_is_reader && (
            <Button className="min-h-11 w-full @sm:w-auto" render={<AppLink href={`${paths.settings()}?tab=tokens`} />}>
              {t(($) => $.read_volume.open_tokens)}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}
