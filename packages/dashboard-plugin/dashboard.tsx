import { useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { Bar, BarChart, Legend, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { multica, MulticaPluginError, type MetricPoint } from "@multica/plugin-sdk";

type Card = { id: string; component: string; title: string; query: string; points: MetricPoint[]; disconnected: boolean };

async function readCards(): Promise<Card[]> {
  const { surface } = await multica.metrics.dashboard();
  return Promise.all((surface?.createSurface.components ?? []).flatMap(({ id, component, title, query }) => {
    if (!query || !title) return [];
    const metric = query.replace(/^delivery\./, "").replace(/^sub2api\./, "sub2api_");
    const card = { id, component, title, query, points: [] as MetricPoint[], disconnected: false };
    return [multica.metrics.query(metric).then(
      (points) => ({ ...card, points }),
      (error: unknown) => {
        if (error instanceof MulticaPluginError && error.status === 409 && query.startsWith("sub2api.")) {
          return { ...card, disconnected: true };
        }
        throw error;
      },
    )];
  }));
}

function valueLabel(query: string, value: number | null) {
  if (value === null) return "No data";
  const text = value.toLocaleString(undefined, { maximumFractionDigits: 2 });
  if (query.includes("usd") && !query.endsWith("_pct")) return `$${text}`;
  if (query.endsWith("_pct")) return `${text}%`;
  if (query.includes("pace")) return `${text}×`;
  if (query.includes("hours")) return `${text} h`;
  return text;
}

function CardBody({ card }: { card: Card }) {
  if (card.disconnected) return <p>Not connected</p>;
  if (!card.points.length) return <p>No data</p>;
  const latest = [...new Map(card.points.map((point) => [point.scope_id, point])).values()];
  const maxAge = card.query.startsWith("sub2api.") ? 30 * 60_000 : 48 * 60 * 60_000;
  const fresh = latest.every((point) => {
    const observed = card.query.startsWith("sub2api.") ? point.updated_at : `${point.at}T00:00:00+07:00`;
    return point.value !== null && point.updated_at && observed &&
      Date.now() - Math.min(Date.parse(observed), Date.parse(point.updated_at)) < maxAge;
  });
  const rows = latest.map((point) => {
    const time = point.updated_at ?? point.at;
    const label = valueLabel(card.query, point.value);
    const series = card.query.startsWith("sub2api.") ? `Account ${point.scope_id}` : point.scope_id;
    const status = card.component === "Status" && point.value !== null
      ? card.query.includes("pace") ? point.value > 1 ? "Over pace" : "On pace" : "Reported"
      : null;
    return { id: point.scope_id, time, series, label, status, date: point.at, source: point.source };
  });
  return <>
    <p>{fresh ? "Fresh" : "Stale"}</p>
    {(card.component === "Line" || card.component === "Bar") && <Trend card={card} series={latest} />}
    {card.component === "Table" ? (
      <table>
        <thead><tr><th scope="col">Series</th><th scope="col">Value</th><th scope="col">Source</th><th scope="col">Updated</th></tr></thead>
        <tbody>{rows.map((row) => <tr key={row.id}><th scope="row">{row.series}</th><td>{row.label}</td><td>{row.source}</td><td><Age time={row.time} /></td></tr>)}</tbody>
      </table>
    ) : <ul>{rows.map((row) => (
      <li key={row.id}>{row.series} <strong>{row.label}</strong> {row.status} · {row.source} · {row.date} · <Age time={row.time} /></li>
    ))}</ul>}
  </>;
}

function Age({ time }: { time: string }) {
  const minutes = Math.max(0, Math.floor((Date.now() - Date.parse(time)) / 60_000));
  const label = minutes < 1 ? "Just now" : minutes < 60 ? `${minutes} min ago` : `${Math.floor(minutes / 60)} h ago`;
  return <time title={new Date(time).toLocaleString()} dateTime={time}>{label}</time>;
}

function Trend({ card, series }: { card: Card; series: MetricPoint[] }) {
  const keys = new Map(series.map((point, i) => [point.scope_id, `s${i}`]));
  const byDay = new Map<string, Record<string, string | number | null>>();
  for (const point of card.points) {
    const day = byDay.get(point.at) ?? { date: point.at };
    day[keys.get(point.scope_id)!] = point.value;
    byDay.set(point.at, day);
  }
  const isBar = card.component === "Bar";
  const Chart = isBar ? BarChart : LineChart;
  const Mark = isBar ? Bar : Line;
  return <ResponsiveContainer width="100%" height={190}>
    <Chart data={[...byDay.values()]}>
      <XAxis dataKey="date" /><YAxis /><Legend /><Tooltip />
      {[...keys].map(([label, key], i) => {
        const color = `var(--chart-${i % 5 + 1})`;
        return <Mark key={key} dataKey={key} name={label} stroke={color} fill={color} isAnimationActive={false} />;
      })}
    </Chart>
  </ResponsiveContainer>;
}

function Dashboard() {
  const [cards, setCards] = useState<Card[]>();
  const [busy, setBusy] = useState(true);
  const [failed, setFailed] = useState(false);
  const refresh = async () => {
    setBusy(true);
    setFailed(false);
    try {
      setCards(await readCards());
    } catch (error) {
      if (error instanceof MulticaPluginError && [401, 403, 404].includes(error.status)) setCards(undefined);
      setFailed(true);
    } finally {
      setBusy(false);
    }
  };
  useEffect(() => {
    void refresh();
    const observer = new ResizeObserver(() => multica.ui.resize(document.body.scrollHeight + 16));
    observer.observe(document.body);
    return () => observer.disconnect();
  }, []);
  return <main aria-busy={busy}>
    <style>{`
      body { color: var(--foreground); font: 14px var(--font-ui, system-ui); margin: 8px; }
      .cards { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 260px), 1fr)); gap: 12px; }
      section { min-width: 0; padding: 16px; background: var(--surface); border: 1px solid var(--border); border-radius: var(--radius-card, 8px); }
      button { margin-bottom: 12px; } ul { padding-inline-start: 20px; } td, th { text-align: start; padding: 4px; }
    `}</style>
    <button disabled={busy} onClick={() => void refresh()}>{failed ? "Retry refresh" : "Refresh"}</button>
    {busy && !cards && <p role="status">Loading dashboard…</p>}
    {failed && <p role="alert">Could not refresh the dashboard.</p>}
    {cards?.length === 0 && <p>Save cards with multica dashboard set.</p>}
    {cards?.some((card) => card.query === "delivery.merged_prs") && <p>Review wait, deployments and acceptances: no verified RC-663 series.</p>}
    <div className="cards">{cards?.map((card) => (
      <section key={card.id} aria-label={card.title}><h2>{card.title}</h2><CardBody card={card} /></section>
    ))}</div>
  </main>;
}

const element = document.body.appendChild(document.createElement("div"));
createRoot(element).render(<Dashboard />);
