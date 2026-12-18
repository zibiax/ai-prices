const nf0 = new Intl.NumberFormat("sv-SE", { maximumFractionDigits: 0 });
const nf1 = new Intl.NumberFormat("sv-SE", { maximumFractionDigits: 1 });
const pct = v => { const r = Math.round(v * 10) / 10; return (r > 0 ? "+" : r < 0 ? "−" : "±") + nf1.format(Math.abs(r)) + "%"; };
const fmtVal = (v, fmt) => v == null ? "–" : fmt === "index" ? nf1.format(v) : fmt === "kr" ? nf0.format(v) + " kr" : nf0.format(v) + " " + fmt;
const css = n => getComputedStyle(document.documentElement).getPropertyValue(n).trim();
const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };
const when = t => new Date(t * 1000).toLocaleString("en-GB", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
const day = t => new Date(t * 1000).toLocaleDateString("en-GB", { day: "numeric", month: "short" });

function verdict(c) {
  const t = c.trend;
  if (t == null) return { cls: "watching", word: "Watching", arrow: "" };
  if (t <= -0.5) return { cls: "falling", word: "Falling", arrow: "↓" };
  if (t >= 0.5) return { cls: "rising", word: "Rising", arrow: "↑" };
  return { cls: "steady", word: "Steady", arrow: "→" };
}
function deltaText(c) {
  if (c.trend != null) return pct(c.trend) + " per week";
  if (c.ts.length > 1) return pct((c.index[c.index.length - 1] / c.index[0] - 1) * 100) + " since " + day(c.ts[0]);
  return "First scan " + day(c.ts[0]);
}
function summaryText(c, p) {
  const v = verdict(c), first = day(c.ts[0]);
  const add = (s, bold) => bold ? p.append(el("b", null, s)) : p.append(document.createTextNode(s));
  if (v.cls === "watching") add(`Tracking since ${first}. A verdict needs at least two days of scans. `);
  else if (c.d30 != null) { add("Over the last 30 days, prices have "); add(c.d30 < 0 ? `fallen ${pct(c.d30).slice(1)}` : `risen ${pct(c.d30).slice(1)}`, true); add(". "); }
  else if (c.d7 != null) { add("Over the last 7 days, prices have "); add(c.d7 < 0 ? `fallen ${pct(c.d7).slice(1)}` : `risen ${pct(c.d7).slice(1)}`, true); add(". "); }
  else { add(`Since ${first}, the price index is `); add(pct(c.index[c.index.length - 1] - 100), true); add(". "); }
  if (c.spot && c.spot.value != null) { add(c.spot.label + ": "); add(fmtVal(c.spot.value, "kr"), true); add(". "); }
  if (c.headline && c.headline.typical != null) { add(`Typical price per ${c.unit}: `); add(fmtVal(c.headline.typical, "kr"), true); add("."); }
}

const board = document.getElementById("board"), jump = document.getElementById("jump");
const sections = document.getElementById("sections"), scan = document.getElementById("scan");

// ---------- header + verdict board
function renderBoard(DATA) {
  scan.replaceChildren("Last scan ", el("b", null, when(DATA.lastScan)), ".");
  if (DATA.nextScan) scan.append(" Next scan around ", el("b", null, when(DATA.nextScan)), ".");
  board.replaceChildren(); jump.replaceChildren();
for (const c of DATA.categories) {
  const v = verdict(c), li = el("li"), a = el("a", "chip");
  a.href = "#" + c.key;
  a.setAttribute("aria-label", `${c.label}: ${v.word}, ${deltaText(c)}`);
  a.append(el("span", "notch"), el("span", "dot"), el("p", "name", c.label));
  const vd = el("p", "verdict v-" + v.cls); if (v.arrow) vd.append(el("span", "arrow", v.arrow));
  vd.append(el("span", null, v.word));
  a.append(vd, el("p", "delta", deltaText(c)));
  if (c.spot && c.spot.value != null) a.append(el("p", "price", fmtVal(c.spot.value, "kr")), el("p", "price-label", c.spot.label.replace(" in stock", "")));
  li.append(a); board.append(li);
  const j = el("a", null, c.label); j.href = "#" + c.key; jump.append(j);
}
}

// ---------- charts
const charts = [];
function makeChart(host, title, fmt, ts, names, values, lead, since) {
  const panel = el("div", "panel" + (lead ? " lead" : ""));
  panel.append(el("h3", null, title));
  if (since) panel.append(el("p", "chart-note", `Before ${day(since)}: daily lowest price from Prisjakt's price history (stock status not known).`));
  const box = el("div", "chart"); panel.append(box); host.append(panel);
  const few = ts.length < 40;
  const series = [{ value: (u, t) => t == null ? "–" : when(t) }];
  names.forEach((n, i) => series.push({
    label: n, stroke: lead ? css("--gold") : css("--s" + (i % 6 + 1)), width: 2, spanGaps: true,
    points: { show: few, size: 7, width: 2, fill: css("--panel") },
    value: (u, v) => fmtVal(v, fmt),
  }));
  const axis = { stroke: css("--silk-2"), font: "12px Archivo, system-ui, sans-serif",
    grid: { stroke: css("--trace"), width: 1 }, ticks: { stroke: css("--trace-hi"), width: 1, size: 4 } };
  pending.push(() => {
  const u = new uPlot({
    width: Math.max(260, box.clientWidth), height: 230, series,
    legend: { show: true, live: true },
    hooks: {  // show the latest values when not hovering
      ready: [u => u.setLegend({ idx: u.data[0].length - 1 })],
      setCursor: [u => { if (u.cursor.idx == null) u.setLegend({ idx: u.data[0].length - 1 }); }],
    },
    cursor: { y: false, points: { size: 9, fill: css("--panel") }, drag: { x: false, y: false } },
    scales: { x: { time: true }, y: { range: (u, mn, mx) => {
      if (mn == null) return [0, 1];
      const pad = Math.max((mx - mn) * 0.15, Math.abs(mx) * 0.03 || 1);
      return [Math.max(0, mn - pad), mx + pad];
    } } },
    axes: [{ ...axis }, { ...axis, size: 62, values: (u, vs) => vs.map(v => fmt === "index" ? nf0.format(v) : nf0.format(v)) }],
  }, [ts, ...values], box);
  charts.push({ u, ts, box });
  ro.observe(box);
  });
}
const pending = [];
const ro = new ResizeObserver(entries => {
  for (const e of entries) {
    const c = charts.find(c => c.box === e.target);
    const w = Math.max(260, Math.floor(e.contentRect.width));
    if (c && Math.abs(c.u.width - w) > 1) c.u.setSize({ width: w, height: 230 });
  }
});

function renderSections(DATA) {
  for (const { u } of charts) u.destroy();
  charts.length = 0; ro.disconnect(); sections.replaceChildren();
for (const c of DATA.categories) {
  const s = el("section", "cat"); s.id = c.key;
  sections.append(s);  // in the DOM first, so charts can measure their width
  s.append(el("h2", null, c.label));
  const p = el("p", "summary"); summaryText(c, p); s.append(p);
  const g = el("div", "charts"); s.append(g);
  makeChart(g, "Price index for the same products (start = 100)", "index", c.ts, ["Index"], [c.index], true);
  for (const ch of c.charts) makeChart(g, ch.title, ch.fmt, ch.ts || c.ts, ch.names, ch.values, false, ch.since);

  // table view of every series
  const det = el("details"); det.append(el("summary", null, "Show as table"));
  const wrap = el("div", "table-wrap"), t = el("table"), hr = el("tr");
  hr.append(el("th", null, "Series"), el("th", "num", "Latest"), el("th", "num", "First"), el("th", "num", "Change"));
  t.append(hr);
  const row = (name, vals, fmt) => {
    const nn = vals.filter(v => v != null); if (!nn.length) return;
    const r = el("tr"), f = nn[0], l = nn[nn.length - 1];
    r.append(el("td", null, name), el("td", "num", fmtVal(l, fmt)), el("td", "num", fmtVal(f, fmt)), el("td", "num", f ? pct((l / f - 1) * 100) : "–"));
    t.append(r);
  };
  row("Price index", c.index, "index");
  for (const ch of c.charts) {
    const group = ch.title.replace(/ \(.*\)$/, "").replace(/: .*/, "");
    ch.names.forEach((n, i) => row(`${group}, ${n}`, ch.values[i], ch.fmt));
  }
  wrap.append(t); det.append(wrap); s.append(det);
}
  pending.splice(0).forEach(f => f());
  applyRange();
}

// ---------- time range: scopes every chart
let days = 0;
function applyRange() {
  for (const { u, ts } of charts) {
    const max = ts[ts.length - 1], min = days ? Math.max(ts[0], max - days * 86400) : ts[0];
    if (max - min < 86400) u.setScale("x", { min: min - 43200, max: max + 43200 });
    else u.setScale("x", { min, max });
  }
}
document.getElementById("range").addEventListener("click", e => {
  const b = e.target.closest("button"); if (!b) return;
  days = +b.dataset.days;
  for (const x of e.currentTarget.children) x.setAttribute("aria-pressed", String(x === b));
  applyRange();
});

// ---------- load data; re-check every 10 minutes and redraw after a new scan
let shownScan = 0;
async function load() {
  try {
    const r = await fetch("/api/data", { cache: "no-cache" });
    if (!r.ok) throw new Error("HTTP " + r.status);
    const DATA = await r.json();
    if (!DATA.categories.length) {
      scan.textContent = "No scans yet. The first scan starts when the server does and takes about five minutes.";
      return;
    }
    if (DATA.lastScan === shownScan) { renderBoard(DATA); return; }
    shownScan = DATA.lastScan;
    renderBoard(DATA);
    renderSections(DATA);
    if (location.hash) document.getElementById(location.hash.slice(1))?.scrollIntoView();
  } catch (err) {
    if (!shownScan) scan.textContent = `Couldn't load prices (${err.message}). Reload the page to try again.`;
  }
}
load();
setInterval(load, 10 * 60 * 1000);
