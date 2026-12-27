"use strict";

document.documentElement.classList.toggle(
  "standalone",
  window.matchMedia("(display-mode: standalone)").matches || navigator.standalone === true,
);

const RESOURCE_POLL_INTERVAL_MS = 5_000;
const SESSION_POLL_INTERVAL_MS = 15_000;
const HISTORY_WINDOW_MS = 5 * 60_000;
const MAX_POINTS = Math.ceil(HISTORY_WINDOW_MS / RESOURCE_POLL_INTERVAL_MS) + 1;
const SVG_NS = "http://www.w3.org/2000/svg";
const CHART_RANGES = [
  ["live", "Na żywo", 0],
  ["1h", "1h", 60 * 60_000],
  ["6h", "6h", 6 * 60 * 60_000],
  ["12h", "12h", 12 * 60 * 60_000],
  ["24h", "24h", 24 * 60 * 60_000],
  ["7d", "Tydzień", 7 * 24 * 60 * 60_000],
  ["30d", "30 dni", 30 * 24 * 60 * 60_000],
  ["90d", "90 dni", 90 * 24 * 60 * 60_000],
];
const RANGE_REFRESH_MS = 60_000;
const CHART_RANGE_KEY = "siloscope.chartRange";

function storedChartRange() {
  try {
    const value = window.localStorage.getItem(CHART_RANGE_KEY);
    return CHART_RANGES.some(([key]) => key === value) ? value : "live";
  } catch {
    return "live";
  }
}

const state = {
  chartMinutes: 5,
  range: storedChartRange(),
  rangeData: null,
  rangeLoadedAt: 0,
  rangeInFlight: false,
  metricsAvailable: true,
  nodeHistory: new Map(),
  cpu: [],
  memory: [],
  network: [],
  sessions: [],
  nodes: [],
  resourceTimer: null,
  sessionTimer: null,
  resourceInFlight: false,
  sessionInFlight: false,
  resourceOK: null,
  sessionsOK: null,
  nodesOK: null,
  lastSuccessAt: null,
  freshness: {},
  freshnessTimer: null,
  view: "system",
  viewScroll: { system: 0, infrastructure: 0, playing: 0, history: 0, stats: 0, tasks: 0, subtitles: 0, requests: 0, settings: 0, library: 0 },
};

if (document.documentElement.dataset.libraryEnabled !== "true") {
  delete state.viewScroll.library;
  document.querySelector('[data-tab="library"]').remove();
}

const chartViews = new Map();

const elements = {
  connection: document.querySelector("#connection-status"),
  updatedLabel: document.querySelector("#updated-label"),
  refreshButton: document.querySelector("#refresh-button"),
  cpuValue: document.querySelector("#cpu-value"),
  cpuDetail: document.querySelector("#cpu-detail"),
  ramValue: document.querySelector("#ram-value"),
  ramDetail: document.querySelector("#ram-detail"),
  cpuChart: document.querySelector("#cpu-chart"),
  ramChart: document.querySelector("#ram-chart"),
  networkChart: document.querySelector("#network-chart"),
  downloadValue: document.querySelector("#download-value"),
  uploadValue: document.querySelector("#upload-value"),
  networkDetail: document.querySelector("#network-detail"),
  networkScaleMax: document.querySelector("#network-scale-max"),
  networkScaleMid: document.querySelector("#network-scale-mid"),
  cpuRangeStart: document.querySelector("#cpu-range-start"),
  ramRangeStart: document.querySelector("#ram-range-start"),
  networkRangeStart: document.querySelector("#network-range-start"),
  diskList: document.querySelector("#disk-list"),
  nodes: document.querySelector("#nodes"),
  nodeSummary: document.querySelector("#node-summary"),
  resourceMessage: document.querySelector("#resource-message"),
  sessions: document.querySelector("#sessions"),
  sessionCount: document.querySelector("#session-count"),
  sessionMessage: document.querySelector("#session-message"),
  playingBadge: document.querySelector("#playing-badge"),
  nodesBadge: document.querySelector("#nodes-badge"),
  viewSections: document.querySelectorAll("[data-view]"),
  tabButtons: document.querySelectorAll("[data-tab]"),
};

function setConnection(kind, label) {
  if (!elements.connection) return;
  const live = kind === "live";
  elements.connection.className = `live-indicator status-${live ? "live" : "offline"}`;
  elements.connection.setAttribute("aria-label", label);
  elements.connection.title = label;
}

// The phone tab bar scrolls sideways; keep the open tab in view.
function revealTab(button) {
  const list = button.parentElement;
  if (!list || list.scrollWidth <= list.clientWidth) return;
  const left = button.getBoundingClientRect().left - list.getBoundingClientRect().left + list.scrollLeft;
  if (left < list.scrollLeft) list.scrollTo({ left, behavior: "smooth" });
  else if (left + button.offsetWidth > list.scrollLeft + list.clientWidth) list.scrollTo({ left: left + button.offsetWidth - list.clientWidth, behavior: "smooth" });
}

function setView(view) {
  if (!Object.hasOwn(state.viewScroll, view)) return;
  const scrollPane = document.querySelector(".page-shell");
  state.viewScroll[state.view] = scrollPane.scrollTop;
  state.view = view;
  for (const section of elements.viewSections) section.hidden = section.dataset.view !== view;
  window.dispatchEvent(new Event("monitor-view-change"));
  for (const button of elements.tabButtons) {
    const selected = button.dataset.tab === (view === "history" ? "playing" : view);
    button.classList.toggle("active", selected);
    button.setAttribute("aria-selected", String(selected));
    if (selected) revealTab(button);
  }
  window.requestAnimationFrame(() => {
    scrollPane.scrollTo(0, state.viewScroll[view]);
    redrawCharts();
  });
}

function nextPaint() {
  return new Promise((resolve) => window.requestAnimationFrame(() => window.requestAnimationFrame(resolve)));
}

function redrawCharts() {
  renderChart(elements.cpuChart, chartSeries("cpu"), MonitorPreferences.color("--cpu"), elements.cpuRangeStart);
  renderNetworkChart();
  renderChart(elements.ramChart, chartSeries("memory"), MonitorPreferences.color("--ram"), elements.ramRangeStart);
}

function formatUpdatedTime(date) {
  return `Zaktualizowano ${new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), {
    hour: "numeric",
    minute: "2-digit",
    second: "2-digit",
  }).format(date)}`;
}

function formatMegabytes(value) {
  if (!Number.isFinite(value)) return "--";
  if (value >= 1024) return `${(value / 1024).toFixed(1)} GiB`;
  return `${Math.round(value)} MiB`;
}

function validPercent(value) {
  return Number.isFinite(value) ? Math.min(100, Math.max(0, value)) : null;
}

function appendSample(series, sample) {
  const cutoff = sample.t - HISTORY_WINDOW_MS;
  const previous = series.at(-1);
  if (previous && previous.t === sample.t) {
    series[series.length - 1] = sample;
  } else {
    series.push(sample);
  }
  while (series.length > MAX_POINTS || (series[0] && series[0].t < cutoff)) {
    series.shift();
  }
}

function svgElement(name, attributes = {}) {
  const element = document.createElementNS(SVG_NS, name);
  for (const [key, value] of Object.entries(attributes)) {
    element.setAttribute(key, String(value));
  }
  return element;
}

function seriesPaths(points, now, start, maximum = 100, valueKey = "value") {
  const paths = [];
  let current = [];
  const duration = Math.max(1, now - start);

  for (const point of points) {
    const value = point[valueKey];
    if (point.t < start || point.t > now || value === null) {
      if (current.length) paths.push(current);
      current = [];
      continue;
    }
    current.push({
      x: ((point.t - start) / duration) * 600,
      y: 170 - (value / maximum) * 170,
    });
  }
  if (current.length) paths.push(current);
  return paths;
}

function bandwidthCeiling(points) {
  const peak = Math.max(0, ...points.flatMap((point) => [point.download || 0, point.upload || 0]));
  if (peak <= 0) return 1_000_000;
  const magnitude = 10 ** Math.floor(Math.log10(peak));
  const normalized = peak / magnitude;
  const step = normalized <= 1 ? 1 : normalized <= 2 ? 2 : normalized <= 5 ? 5 : 10;
  return step * magnitude;
}

function formatBandwidth(bitsPerSecond, compact = false) {
  const value = Number(bitsPerSecond);
  if (!Number.isFinite(value)) return "--";
  if (value >= 1_000_000_000) return `${(value / 1_000_000_000).toFixed(compact ? 1 : 2)} Gbps`;
  if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(compact ? 0 : 1)} Mbps`;
  if (value >= 1_000) return `${(value / 1_000).toFixed(compact ? 0 : 1)} kbps`;
  return `${Math.round(value)} bps`;
}

function smoothPath(points) {
  if (points.length < 3) {
    return points
      .map((point, index) => `${index === 0 ? "M" : "L"} ${point.x.toFixed(1)} ${point.y.toFixed(1)}`)
      .join(" ");
  }

  const commands = [`M ${points[0].x.toFixed(1)} ${points[0].y.toFixed(1)}`];
  for (let index = 0; index < points.length - 1; index += 1) {
    const previous = points[Math.max(0, index - 1)];
    const current = points[index];
    const next = points[index + 1];
    const following = points[Math.min(points.length - 1, index + 2)];
    const control1X = current.x + (next.x - previous.x) / 6;
    const control1Y = Math.min(170, Math.max(0, current.y + (next.y - previous.y) / 6));
    const control2X = next.x - (following.x - current.x) / 6;
    const control2Y = Math.min(170, Math.max(0, next.y - (following.y - current.y) / 6));
    commands.push(
      `C ${control1X.toFixed(1)} ${control1Y.toFixed(1)}, ${control2X.toFixed(1)} ${control2Y.toFixed(1)}, ${next.x.toFixed(1)} ${next.y.toFixed(1)}`,
    );
  }
  return commands.join(" ");
}

function appendChartFill(svg, paths, color, key) {
  const layer = svgElement("g", { class: "chart-fill", "pointer-events": "none" });
  const definitions = svgElement("defs", {});
  layer.append(definitions);
  paths.forEach((segment, index) => {
    if (segment.length < 2) return;
    const gradientId = `${svg.id}-${key}-fill-${index}`;
    const gradient = svgElement("linearGradient", {
      id: gradientId,
      gradientUnits: "userSpaceOnUse",
      x1: 0,
      x2: 0,
      y1: Math.min(169, ...segment.map((point) => point.y)),
      y2: 170,
    });
    gradient.append(
      svgElement("stop", { offset: "0%", "stop-color": color, "stop-opacity": 0.32 }),
      svgElement("stop", { offset: "100%", "stop-color": color, "stop-opacity": 0 }),
    );
    definitions.append(gradient);
    layer.append(svgElement("path", {
      d: `${smoothPath(segment)} L ${segment.at(-1).x.toFixed(1)} 170 L ${segment[0].x.toFixed(1)} 170 Z`,
      fill: `url(#${gradientId})`,
    }));
  });
  svg.insertBefore(layer, svg.querySelector(".chart-line"));
}

function historyLabel(duration) {
  if (duration >= HISTORY_WINDOW_MS) return "5 min temu";
  if (duration < 60_000) return `${Math.max(1, Math.round(duration / 1000))} s temu`;
  return `${Math.max(1, Math.round(duration / 60_000))} min temu`;
}

function chartSeries(key) {
  return state.range === "live" ? state[key] : state.rangeData?.[key] || [];
}

function rangeSpan(range = state.range) {
  return CHART_RANGES.find(([key]) => key === range)?.[2] || 0;
}

// chartWindow returns the time span a chart covers: the last few minutes of
// live samples, or the whole selected range from Siloscope's database.
function chartWindow(points) {
  const now = Date.now();
  if (state.range !== "live") {
    const hasData = points.some((point) => point.value !== null || point.download != null || point.upload != null);
    return { now, start: now - rangeSpan(), label: hasData ? `${state.range} temu` : "Brak historii", hasData };
  }
  const firstSample = points.find((point) => point.t >= now - HISTORY_WINDOW_MS);
  const collectedDuration = firstSample ? Math.min(state.chartMinutes * 60_000, Math.max(0, now - firstSample.t)) : 0;
  const displayDuration = Math.max(RESOURCE_POLL_INTERVAL_MS, collectedDuration);
  return { now, start: now - displayDuration, label: firstSample ? historyLabel(collectedDuration) : "Rozpoczęte teraz", hasData: !!firstSample };
}

function rangeDescription() {
  return state.range === "live" ? `ostatnich ${state.chartMinutes} min` : `ostatnich ${state.range}`;
}

function renderChart(svg, points, color, rangeLabel) {
  svg.setAttribute("aria-label", `Użycie ${svg === elements.cpuChart ? "CPU" : "pamięci"} w okresie: ${rangeDescription()}`);
  svg.replaceChildren();
  for (const value of [0, 25, 50, 75, 100]) {
    const y = 170 - (value / 100) * 170;
    svg.append(svgElement("line", { x1: 0, y1: y, x2: 600, y2: y, class: value === 0 ? "chart-grid chart-baseline" : "chart-grid" }));
  }

  const { now, start, label } = chartWindow(points);
  const paths = seriesPaths(points, now, start);
  appendChartFill(svg, paths, color, "usage");
  for (const segment of paths) {
    svg.append(svgElement("path", { d: smoothPath(segment), class: "chart-line", stroke: color }));
  }

  const latest = paths.at(-1)?.at(-1);
  if (latest) {
    if (paths.length === 1 && paths[0].length === 1) {
      svg.append(
        svgElement("line", {
          x1: 0,
          y1: latest.y,
          x2: latest.x,
          y2: latest.y,
          class: "chart-provisional",
          stroke: color,
        }),
      );
    }
  }
  svg.append(svgElement("rect", { x: 0, y: 0, width: 600, height: 170, class: "chart-hit-area" }));
  rangeLabel.textContent = label;
  const view = chartViews.get(svg);
  if (view) {
    view.start = start;
    view.now = now;
    view.points = points.filter((point) => point.t >= start && point.t <= now && point.value !== null);
    if (view.scrubbing && view.clientX !== null) updateScrub(svg, view.clientX);
  }
}

function renderNetworkChart() {
  const svg = elements.networkChart;
  svg.setAttribute("aria-label", `Przepustowość pobierania i wysyłania systemu w okresie: ${rangeDescription()}`);
  svg.replaceChildren();
  for (const value of [0, 25, 50, 75, 100]) {
    const y = 170 - (value / 100) * 170;
    svg.append(svgElement("line", { x1: 0, y1: y, x2: 600, y2: y, class: value === 0 ? "chart-grid chart-baseline" : "chart-grid" }));
  }

  const series = chartSeries("network");
  const { now, start, label } = chartWindow(series);
  const visible = series.filter((point) => point.t >= start && point.t <= now);
  const maximum = bandwidthCeiling(visible);

  for (const [key, color] of [["download", MonitorPreferences.color("--download")], ["upload", MonitorPreferences.color("--upload")]]) {
    const paths = seriesPaths(series, now, start, maximum, key);
    appendChartFill(svg, paths, color, key);
    for (const segment of paths) {
      svg.append(svgElement("path", { d: smoothPath(segment), class: "chart-line", stroke: color }));
    }
  }

  svg.append(svgElement("rect", { x: 0, y: 0, width: 600, height: 170, class: "chart-hit-area" }));
  elements.networkScaleMax.textContent = formatBandwidth(maximum, true);
  elements.networkScaleMid.textContent = formatBandwidth(maximum / 2, true);
  elements.networkRangeStart.textContent = label;

  const view = chartViews.get(svg);
  if (view) {
    view.start = start;
    view.now = now;
    view.maximum = maximum;
    view.points = visible.filter((point) => point.download !== null || point.upload !== null);
    if (view.scrubbing && view.clientX !== null) updateScrub(svg, view.clientX);
  }
}

function formatSampleTime(timestamp) {
  if (state.range !== "live") {
    const options = rangeSpan() > 24 * 60 * 60_000
      ? { weekday: "short", day: "numeric", month: "short", hour: "numeric", minute: "2-digit" }
      : { hour: "numeric", minute: "2-digit" };
    return new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), options).format(new Date(timestamp));
  }
  return new Intl.DateTimeFormat((globalThis.I18N_LOCALE || "pl-PL"), {
    hour: "numeric",
    minute: "2-digit",
    second: "2-digit",
  }).format(new Date(timestamp));
}

function circularMarkerRadiusX(svg, radius) {
  const bounds = svg.getBoundingClientRect();
  if (bounds.width <= 0 || bounds.height <= 0) return radius;
  return radius * (bounds.height / 170) / (bounds.width / 600);
}

function updateScrub(svg, clientX) {
  const view = chartViews.get(svg);
  if (!view || view.points.length === 0) return;

  const bounds = svg.getBoundingClientRect();
  const ratio = Math.min(1, Math.max(0, (clientX - bounds.left) / bounds.width));
  const markerRadius = 6 + (bounds.height > 0 ? 0.75 * 170 / bounds.height : 0.75);
  const trackingColor = view.kind === "network" ? MonitorPreferences.color("--crosshair") : svg === elements.ramChart ? MonitorPreferences.color("--ram") : MonitorPreferences.color("--cpu");
  const targetTime = view.start + ratio * (view.now - view.start);
  const sample = view.points.reduce((nearest, point) => (
    Math.abs(point.t - targetTime) < Math.abs(nearest.t - targetTime) ? point : nearest
  ));
  const x = ((sample.t - view.start) / Math.max(1, view.now - view.start)) * 600;

  if (view.kind === "network") {
    svg.querySelectorAll(".chart-crosshair, .chart-scrub-point").forEach((element) => element.remove());
    svg.append(svgElement("line", { x1: x, y1: 0, x2: x, y2: 170, class: "chart-crosshair", stroke: trackingColor }));
    for (const [key, color] of [["download", MonitorPreferences.color("--download")], ["upload", MonitorPreferences.color("--upload")]]) {
      if (sample[key] === null) continue;
      const y = 170 - (sample[key] / view.maximum) * 170;
      svg.append(svgElement("ellipse", {
        cx: x,
        cy: y,
        rx: circularMarkerRadiusX(svg, markerRadius),
        ry: markerRadius,
        class: "chart-scrub-point",
        fill: color,
      }));
    }
    elements.downloadValue.textContent = formatBandwidth(sample.download);
    elements.uploadValue.textContent = formatBandwidth(sample.upload);
    elements.networkDetail.textContent = `O ${formatSampleTime(sample.t)}`;
    svg.classList.add("is-scrubbing");
    return;
  }

  const y = 170 - (sample.value / 100) * 170;

  svg.querySelectorAll(".chart-crosshair, .chart-scrub-point").forEach((element) => element.remove());
  svg.append(
    svgElement("line", { x1: x, y1: 0, x2: x, y2: 170, class: "chart-crosshair", stroke: trackingColor }),
    svgElement("ellipse", {
      cx: x,
      cy: y,
      rx: circularMarkerRadiusX(svg, markerRadius),
      ry: markerRadius,
      class: "chart-scrub-point",
      fill: trackingColor,
    }),
  );
  view.valueElement.textContent = `${Math.round(sample.value)}%`;
  view.detailElement.textContent = `O ${formatSampleTime(sample.t)}`;
  svg.classList.add("is-scrubbing");
}

document.addEventListener("pointerdown", (event) => {
  for (const [svg, view] of chartViews) {
    if (view.scrubbing && !svg.contains(event.target)) stopScrub(svg);
  }
}, true);

// Live position of a session card: Silo's position plus the time since it was
// read while playing (Silo documents position_updated_at for exactly this).
function clockText(seconds) {
  const total = Math.max(0, Math.floor(seconds));
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const secs = String(total % 60).padStart(2, "0");
  return hours ? `${hours}:${String(minutes).padStart(2, "0")}:${secs}` : `${minutes}:${secs}`;
}

function tickProgress(time, fill) {
  const duration = Number(time.dataset.duration);
  let position = Number(time.dataset.position);
  const updated = Number(time.dataset.updated);
  if (!time.dataset.paused && Number.isFinite(updated)) position += Math.max(0, (Date.now() - updated) / 1000);
  position = Math.min(duration, position);
  time.textContent = `${clockText(position)} / ${clockText(duration)}`;
  if (fill) fill.style.width = `${Math.min(100, Math.max(0, (position / duration) * 100))}%`;
}

window.setInterval(() => {
  for (const time of document.querySelectorAll(".session-progress-time")) {
    tickProgress(time, time.closest(".session-copy")?.querySelector(".progress-fill"));
  }
}, 5_000);

function stopScrub(svg) {
  const view = chartViews.get(svg);
  if (!view) return;
  view.scrubbing = false;
  view.clientX = null;
  svg.classList.remove("is-scrubbing");
  svg.querySelectorAll(".chart-crosshair, .chart-scrub-point").forEach((element) => element.remove());
  if (view.kind === "network") {
    elements.downloadValue.textContent = view.liveDownload;
    elements.uploadValue.textContent = view.liveUpload;
    elements.networkDetail.textContent = view.liveDetail;
    return;
  }
  view.valueElement.textContent = view.liveValue;
  view.detailElement.textContent = view.liveDetail;
}

function setupNetworkChartScrubbing() {
  const svg = elements.networkChart;
  const view = {
    kind: "network",
    points: [],
    maximum: 1_000_000,
    start: Date.now() - RESOURCE_POLL_INTERVAL_MS,
    now: Date.now(),
    scrubbing: false,
    clientX: null,
    liveDownload: "--",
    liveUpload: "--",
    liveDetail: "Przepustowość systemu",
  };
  chartViews.set(svg, view);

  const beginOrMove = (event) => {
    if (event.pointerType !== "mouse" && !view.scrubbing) return;
    view.scrubbing = true;
    view.clientX = event.clientX;
    updateScrub(svg, event.clientX);
  };
  svg.addEventListener("pointerenter", beginOrMove);
  svg.addEventListener("pointermove", beginOrMove);
  svg.addEventListener("pointerdown", (event) => {
    view.scrubbing = true;
    view.clientX = event.clientX;
    svg.setPointerCapture(event.pointerId);
    updateScrub(svg, event.clientX);
  });
  svg.addEventListener("pointerleave", (event) => {
    if (event.pointerType === "mouse") stopScrub(svg);
  });
  // A mouse reading ends with the click; a finger's reading stays until the next tap elsewhere.
  svg.addEventListener("pointerup", (event) => { if (event.pointerType === "mouse") stopScrub(svg); });
}

function setLiveNetworkReadout(download, upload, detail) {
  const view = chartViews.get(elements.networkChart);
  if (!view) return;
  view.liveDownload = download;
  view.liveUpload = upload;
  view.liveDetail = detail;
  if (!view.scrubbing) {
    elements.downloadValue.textContent = download;
    elements.uploadValue.textContent = upload;
    elements.networkDetail.textContent = detail;
  }
}

function setupChartScrubbing(svg, valueElement, detailElement) {
  const view = {
    points: [],
    start: Date.now() - RESOURCE_POLL_INTERVAL_MS,
    now: Date.now(),
    scrubbing: false,
    clientX: null,
    valueElement,
    detailElement,
    liveValue: valueElement.textContent,
    liveDetail: detailElement.textContent,
  };
  chartViews.set(svg, view);

  const beginOrMove = (event) => {
    if (event.pointerType !== "mouse" && !view.scrubbing) return;
    view.scrubbing = true;
    view.clientX = event.clientX;
    updateScrub(svg, event.clientX);
  };
  svg.addEventListener("pointerenter", beginOrMove);
  svg.addEventListener("pointermove", beginOrMove);
  svg.addEventListener("pointerdown", (event) => {
    view.scrubbing = true;
    view.clientX = event.clientX;
    svg.setPointerCapture(event.pointerId);
    updateScrub(svg, event.clientX);
  });
  svg.addEventListener("pointerleave", (event) => {
    if (event.pointerType === "mouse") stopScrub(svg);
  });
  // A mouse reading ends with the click; a finger's reading stays until the next tap elsewhere.
  svg.addEventListener("pointerup", (event) => { if (event.pointerType === "mouse") stopScrub(svg); });
}

function setLiveReadout(svg, value, detail) {
  const view = chartViews.get(svg);
  if (!view) return;
  view.liveValue = value;
  view.liveDetail = detail;
  if (!view.scrubbing) {
    view.valueElement.textContent = value;
    view.detailElement.textContent = detail;
  }
}

// Library sizes come from Silo's catalog (GET /api/library-usage). Disks
// report whole filesystems, so libraries on one NAS share show identical
// figures; the catalog says how much of the share each library holds.
let libraryUsage = [];
let libraryUsageCheckedAt = 0;
let lastDisks = null;

async function loadLibraryUsage() {
  try {
    const response = await fetch("/api/library-usage", { cache: "no-store", signal: AbortSignal.timeout(10000) });
    if (!response.ok) return;
    const payload = await response.json();
    if (Array.isArray(payload?.libraries)) libraryUsage = payload.libraries;
    if (lastDisks) showDisks(lastDisks);
  } catch {}
}

function formatGiB(gib) {
  return gib >= 1024 ? { value: (gib / 1024).toFixed(1), unit: "TiB" } : { value: gib.toFixed(1), unit: "GiB" };
}

function formatBytes(bytes) {
  const size = formatGiB(Number(bytes) / 1024 ** 3);
  return `${size.value} ${size.unit}`;
}

function trimPath(path) {
  return String(path || "").replace(/\/+$/, "").toLowerCase();
}

function libraryOnDisk(library, diskPath) {
  const disk = trimPath(diskPath);
  if (!disk) return false;
  return (library.paths || []).some((raw) => {
    const path = trimPath(raw);
    return path === disk || path.startsWith(`${disk}/`) || disk.startsWith(`${path}/`);
  });
}

function showDisks(disks) {
  lastDisks = disks;
  if (Date.now() - libraryUsageCheckedAt > 5 * 60_000) {
    libraryUsageCheckedAt = Date.now();
    loadLibraryUsage();
  }
  elements.diskList.replaceChildren();
  const available = Array.isArray(disks)
    ? disks.filter((disk) => !disk.unavailable && Number.isFinite(disk.total_gb) && disk.total_gb > 0 && Number.isFinite(disk.used_gb) && disk.used_gb >= 0 && disk.used_gb <= disk.total_gb)
    : [];
  if (available.length === 0) {
    elements.diskList.append(elementWithClass("p", "disk-empty", "Metryki dysków niedostępne"));
    return;
  }

  // Mounts with identical figures are one filesystem that Silo could not
  // identify as shared (network and FUSE mounts), so show them once.
  const groups = [];
  for (const disk of available) {
    const key = disk.scratch ? `scratch:${groups.length}` : `${disk.used_gb}|${disk.total_gb}|${disk.stale === true}`;
    const group = groups.find((candidate) => candidate.key === key);
    if (group) group.disks.push(disk);
    else groups.push({ key, disks: [disk] });
  }
  const mediaGroups = groups.filter((group) => !group.disks[0].scratch);
  const anyPaths = available.some((disk) => disk.path);

  for (const group of groups) {
    const disk = group.disks[0];
    const used = Number(disk.used_gb);
    const total = Number(disk.total_gb);
    const percent = validPercent((used / total) * 100);
    const paths = group.disks.map((item) => item.path).filter(Boolean);
    let libraries = [];
    if (!disk.scratch) {
      libraries = anyPaths ? libraryUsage.filter((library) => paths.some((path) => libraryOnDisk(library, path))) : [];
      // One shared media mount and no path match (paths seen differently by
      // Silo's scanner and its disk sampler): every library lives on it.
      if (libraries.length === 0 && mediaGroups.length === 1) libraries = libraryUsage;
    }
    let label = "Dysk systemowy";
    if (!disk.scratch) {
      const names = libraries.map((library) => library.name).filter(Boolean);
      const folders = [...new Set(paths.map((path) => String(path).replace(/\/+$/, "").split("/").pop()).filter(Boolean))];
      label = names.length > 0 && names.length <= 3 ? names.join(" + ")
        : names.length > 3 ? "Dyski z mediami"
        : folders.length > 0 ? folders.join(" + ")
        : group.disks.length > 1 ? "Dyski z mediami"
        : humanize(disk.role || "Dysk z mediami");
    }
    const row = elementWithClass("div", `disk-row${disk.scratch ? "" : " media-disk"}`);
    const summary = elementWithClass("div", "disk-summary");
    const name = elementWithClass("span", "disk-name", label);
    if (paths.length) name.title = paths.join("\n");
    row.classList.toggle("stale-data", disk.stale === true);
    const track = elementWithClass("div", "disk-track");
    const fill = elementWithClass("div", `disk-fill${percent >= 90 ? " disk-danger" : percent >= 80 ? " disk-warning" : ""}`);
    fill.style.width = `${percent}%`;
    track.append(fill);
    const usedSize = formatGiB(used);
    const totalSize = formatGiB(total);
    summary.append(
      name,
      track,
      elementWithClass("span", "disk-value", `zajęte ${Math.round(percent)}% · ${usedSize.value} ${usedSize.unit} z ${totalSize.value} ${totalSize.unit}${disk.stale ? " · nieaktualne" : ""}`),
    );
    if (libraries.length > 0) {
      const list = elementWithClass("ul", "disk-libraries", "");
      list.setAttribute("aria-label", "Rozmiary bibliotek");
      for (const library of libraries) {
        const item = elementWithClass("li", "disk-library", "");
        const share = total > 0 ? Math.min(100, (Number(library.bytes) / 1024 ** 3 / total) * 100) : 0;
        const bar = elementWithClass("span", "disk-library-bar", "");
        bar.style.setProperty("--share", `${share}%`);
        item.append(
          elementWithClass("span", "disk-library-name", library.name || "Biblioteka"),
          bar,
          elementWithClass("span", "disk-library-size", `${formatBytes(library.bytes)} · ${PL.count(Number(library.files).toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), ["plik", "pliki", "plików"])}`),
        );
        list.append(item);
      }
      summary.append(list);
    }
    const freeSize = formatGiB(total - used);
    const free = elementWithClass("div", "disk-free");
    const amount = elementWithClass("div", "disk-free-amount");
    amount.append(
      elementWithClass("strong", "disk-free-number", freeSize.value),
      elementWithClass("span", "disk-free-unit", freeSize.unit),
    );
    free.setAttribute("aria-label", `wolne ${freeSize.value} ${freeSize.unit}${disk.stale ? ", dane nieaktualne" : ""}`);
    free.append(amount, elementWithClass("span", "disk-free-label", "wolne"));
    row.append(summary, free);
    elements.diskList.append(row);
  }
}

function showResourceSample(payload, hostCPU = null) {
  const system = payload?.system;
  if (!payload?.available || !system) {
    elements.resourceMessage.hidden = false;
    elements.resourceMessage.textContent = "Pomiar zasobów jest niedostępny na tym hoście Silo.";
    elements.cpuDetail.textContent = "Niedostępne";
    elements.ramDetail.textContent = "Niedostępne";
    return;
  }

  elements.resourceMessage.hidden = true;
  const cpu = validPercent(hostCPU ? hostCPU.cpu_pct : Number(system.cpu_pct));
  const used = Number(system.mem_used_mb);
  const total = Number(system.mem_total_mb);
  const memory = total > 0 ? validPercent((used / total) * 100) : null;
  const sampledAt = Date.parse(payload.sampled_at) || Date.now();

  appendSample(state.cpu, { t: hostCPU ? Date.parse(hostCPU.sampled_at) : sampledAt, value: cpu });
  appendSample(state.memory, { t: sampledAt, value: memory });

  const cpuValue = cpu === null ? "--%" : `${Math.round(cpu)}%`;
  const hostLoadDetail = Number.isFinite(hostCPU?.load1) && hostCPU.load1 >= 0
    ? `obciążenie ${hostCPU.load1.toFixed(2)}`
    : "load unavailable";
  const cpuDetail = hostCPU
    ? (hostCPU.cores > 0 ? `rdzenie: ${hostCPU.cores} · ${hostLoadDetail}` : hostLoadDetail)
    : Number.isFinite(system.cores)
    ? `rdzenie: ${system.cores} · obciążenie ${Number(system.load1 || 0).toFixed(2)}`
    : "Łączne użycie";
  const ramValue = memory === null ? "--%" : `${Math.round(memory)}%`;
  const ramDetail = total > 0
    ? `${formatMegabytes(used)} z ${formatMegabytes(total)}`
    : "Pojemność niedostępna";
  setLiveReadout(elements.cpuChart, cpuValue, cpuDetail);
  setLiveReadout(elements.ramChart, ramValue, ramDetail);
  showDisks(system.disks);

  renderChart(elements.cpuChart, chartSeries("cpu"), MonitorPreferences.color("--cpu"), elements.cpuRangeStart);
  renderChart(elements.ramChart, chartSeries("memory"), MonitorPreferences.color("--ram"), elements.ramRangeStart);
}

function recordResourceGap() {
  const now = Date.now();
  appendSample(state.cpu, { t: now, value: null });
  appendSample(state.memory, { t: now, value: null });
  renderChart(elements.cpuChart, chartSeries("cpu"), MonitorPreferences.color("--cpu"), elements.cpuRangeStart);
  renderChart(elements.ramChart, chartSeries("memory"), MonitorPreferences.color("--ram"), elements.ramRangeStart);
}

function elementWithClass(tag, className, text) {
  const element = document.createElement(tag);
  element.className = className;
  if (text !== undefined) element.textContent = text;
  return element;
}

function humanize(value) {
  const normalized = String(value || "").trim().toLowerCase();
  const knownLabels = {
    audio: "Transkodowanie audio",
    direct: "Odtwarzanie bezpośrednie",
    direct_play: "Odtwarzanie bezpośrednie",
    hls: "HLS",
    remux: "Remux",
    transcode: "Transkodowanie",
    unknown: "Nieznany",
  };
  if (knownLabels[normalized]) return knownLabels[normalized];
  return normalized
    .replace(/[_-]+/g, " ")
    .replace(/(^|[^\p{L}\p{N}])(\p{L})/gu, (_, before, letter) => before + letter.toUpperCase());
}

function sessionTitle(session) {
  const isEpisode = session.series_name && session.season_number != null && session.episode_number != null;
  if (isEpisode) {
    return session.series_name;
  }
  return session.media_title || "Nieznany tytuł";
}

function sessionSubtitle(session) {
  if (session.series_name && session.season_number != null && session.episode_number != null) {
    const episodeName = session.episode_name || (session.media_title !== session.series_name ? session.media_title : "");
    return [`S${session.season_number} · E${session.episode_number}`, episodeName].filter(Boolean).join(" — ");
  }
  if (session.subtitle) return session.subtitle;
  const kinds = { movie: "Film", episode: "Odcinek", series: "Serial" };
  return kinds[session.media_type] || humanize(session.media_type || "Media");
}

function relativeTime(value) {
  const timestamp = Date.parse(value);
  if (!Number.isFinite(timestamp)) return "Na żywo";
  const minutes = Math.max(0, Math.floor((Date.now() - timestamp) / 60_000));
  if (minutes < 1) return "Przed chwilą";
  if (minutes < 60) return `${minutes} min temu`;
  const hours = Math.floor(minutes / 60);
  return `${hours} godz. temu`;
}

function resolutionLabel(value) {
  const resolution = String(value || "").trim().toLowerCase();
  if (!resolution || resolution === "unknown") return "";
  if (["4k", "uhd", "2160", "2160p"].includes(resolution)) return "4K";
  const dimensions = resolution.match(/^(\d+)\s*x\s*(\d+)$/);
  if (dimensions) {
    const width = Number(dimensions[1]);
    const height = Number(dimensions[2]);
    if (width >= 3800 || height >= 2160) return "4K";
    if (width >= 1900 || height >= 1080) return "1080p";
    if (width >= 1280 || height >= 720) return "720p";
    if (height >= 576) return "576p";
    if (height > 0) return height > 480 || width >= 640 ? "480p" : `${height}p`;
    return "";
  }
  if (/^\d+$/.test(resolution)) return `${resolution}p`;
  return /^\d+[pi]$/.test(resolution) ? resolution : "";
}

function audioLabel(codec, profile) {
  const normalized = String(codec || "").trim().toLowerCase();
  if (!normalized || ["unknown", "copy", "none"].includes(normalized)) return "";
  const detail = String(profile || "").trim().toLowerCase();
  if (["dts", "dca"].includes(normalized)) {
    if (["ma", "dts-hd ma", "dts-hd master audio"].includes(detail)) return "DTS-HD MA";
    if (["hra", "dts-hd hra", "dts-hd high resolution audio"].includes(detail)) return "DTS-HD HRA";
    return "DTS";
  }
  return ({ ac3: "DD", eac3: "DD+", "e-ac-3": "DD+", "ac-3": "DD", dtshd: "DTS-HD", dts_hd: "DTS-HD", dts_hd_ma: "DTS-HD MA", truehd: "TrueHD", aac: "AAC", flac: "FLAC", opus: "Opus", mp3: "MP3" })[normalized] || normalized.toUpperCase();
}

function playbackDetails(session) {
  const sourceResolution = resolutionLabel(session.source_video_resolution);
  const targetResolution = resolutionLabel(session.target_resolution);
  const sourceAudio = audioLabel(session.source_audio_codec, session.source_audio_profile);
  const targetAudio = audioLabel(session.target_audio_codec);
  const changed = (source, target) => source && target && source !== target ? `${source} → ${target}` : target || source;
  const toneMap = ({ software: "Mapowanie tonów SW", hardware: "Mapowanie tonów HW" })[session.tone_map_mode] || "";
  return { resolution: changed(sourceResolution, targetResolution), audio: changed(sourceAudio, targetAudio), toneMap };
}

function fileBitrateLabel(value) {
  if (!Number.isFinite(value) || value <= 0) return "";
  const mbps = value / 1000;
  return `${Number(mbps.toPrecision(3))} Mbps`;
}

function addTag(container, text, className = "") {
  if (!text) return;
  const tag = elementWithClass("span", `tag ${className}`.trim(), text);
  tag.title = text;
  container.append(tag);
}

function playbackIcon(className) {
  const wrapper = elementWithClass("span", className);
  wrapper.setAttribute("aria-hidden", "true");
  wrapper.append(elementWithClass("span", "ui-icon icon-playing"));
  return wrapper;
}

const playbackStops = new Map();
const selectedPlayback = new Set();
let playbackSelectionMode = false;
let playbackBatchPending = false;
const selectionToggle = document.querySelector("#playback-select");
const terminateSelected = document.querySelector("#playback-terminate");

function playbackTarget(session) {
  const id = session.session_id || session.id;
  return id ? { source: "silo", id: String(id), key: `silo:${id}` } : null;
}

function updatePlaybackSelection() {
  elements.sessions.classList.toggle("selection-mode", playbackSelectionMode);
  const selectionLabel = playbackSelectionMode ? "Anuluj zaznaczanie" : "Zaznacz sesje do zatrzymania";
  selectionToggle.setAttribute("aria-label", selectionLabel);
  selectionToggle.title = selectionLabel;
  selectionToggle.setAttribute("aria-pressed", String(playbackSelectionMode));
  selectionToggle.disabled = playbackBatchPending;
  terminateSelected.hidden = !playbackSelectionMode;
  terminateSelected.textContent = playbackBatchPending ? "Zatrzymywanie..." : `Zatrzymaj (${selectedPlayback.size})`;
  terminateSelected.disabled = playbackBatchPending || selectedPlayback.size === 0;
  for (const shell of elements.sessions.querySelectorAll(".session-selectable")) {
    const checkbox = shell.querySelector("input");
    const key = shell.dataset.playbackKey;
    checkbox.checked = selectedPlayback.has(key);
    checkbox.disabled = !key || playbackBatchPending || Boolean(playbackStops.get(key)?.pending);
    checkbox.tabIndex = playbackSelectionMode ? 0 : -1;
    shell.querySelector(".session-selection").inert = !playbackSelectionMode;
    shell.querySelector(".session-stop-status").textContent = playbackStops.get(key)?.message || "";
  }
}

selectionToggle.addEventListener("click", () => {
  playbackSelectionMode = !playbackSelectionMode;
  selectedPlayback.clear();
  updatePlaybackSelection();
});
document.addEventListener("keydown", event => {
  if (event.key === "Escape" && playbackSelectionMode && !playbackBatchPending) {
    playbackSelectionMode = false;
    selectedPlayback.clear();
    updatePlaybackSelection();
    selectionToggle.focus();
  }
});

terminateSelected.addEventListener("click", async () => {
  if (playbackBatchPending) return;
  const targets = new Map(state.sessions.map(playbackTarget).filter(Boolean).filter(target => selectedPlayback.has(target.key) && !playbackStops.get(target.key)?.pending).map(target => [target.key, target]));
  if (!targets.size) return;
  playbackBatchPending = true;
  for (const key of targets.keys()) playbackStops.set(key, { pending: true, message: "Zatrzymywanie odtwarzania..." });
  updatePlaybackSelection();
  await Promise.all(Array.from(targets.values(), async ({ source, id, key }) => {
    try {
      const response = await fetch("/api/playback/terminate", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" },
        body: JSON.stringify({ source, id }),
        signal: AbortSignal.timeout(15000),
      });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error || "Żądanie zatrzymania nie powiodło się");
      playbackStops.set(key, { pending: !result.preview, message: result.preview ? "Tylko podgląd; odtwarzanie bez zmian." : "Zlecono zatrzymanie; czekam na koniec odtwarzania." });
      selectedPlayback.delete(key);
      if (!result.preview) setTimeout(() => {
        if (playbackStops.get(key)?.pending) {
          playbackStops.set(key, { pending: false, message: "Zlecono zatrzymanie. Sprawdź odtwarzanie przed ponowną próbą." });
          updatePlaybackSelection();
        }
      }, 30000);
    } catch (error) {
      playbackStops.set(key, { pending: false, message: error.name === "TimeoutError" ? "Zatrzymanie niepotwierdzone. Sprawdź odtwarzanie przed ponowną próbą." : error.message });
    }
    updatePlaybackSelection();
  }));
  playbackBatchPending = false;
  updatePlaybackSelection();
});

// Per-card controls: pause or resume, a message to this viewer, and ending the stream.
const sessionNotes = new Map();

function sessionActions(session) {
  const id = session.session_id;
  const bar = elementWithClass("div", "session-actions");
  const note = elementWithClass("p", "session-action-note");
  note.setAttribute("role", "status");
  const saved = sessionNotes.get(id);
  if (saved && saved.until > Date.now()) note.textContent = saved.text;
  const say = (text) => {
    note.textContent = text;
    sessionNotes.set(id, { text, until: Date.now() + 20_000 });
  };
  const button = (label, className, onClick) => {
    const element = elementWithClass("button", `session-action ${className}`, label);
    element.type = "button";
    element.addEventListener("click", async (event) => {
      event.stopPropagation();
      element.disabled = true;
      try { await onClick(); } finally { element.disabled = false; }
    });
    return element;
  };
  const post = async (path, body) => {
    const response = await fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(20000),
    });
    const result = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(result.error || "Silo nie przyjęło polecenia");
    return result;
  };
  const paused = Boolean(session.is_paused);
  bar.append(
    button(paused ? "▶ Wznów" : "Ⅱ Pauza", "", async () => {
      const who = session.username || "użytkownika";
      if (!window.confirm(paused ? `Wznowić odtwarzanie „${sessionTitle(session)}” u ${who}?` : `Wstrzymać odtwarzanie „${sessionTitle(session)}” u ${who}?`)) return;
      say(paused ? "Wznawianie…" : "Pauzowanie…");
      try {
        await post("/api/playback/command", { id, action: paused ? "resume" : "pause" });
        say(paused ? "Wysłano wznowienie." : "Wysłano pauzę.");
        window.setTimeout(() => void refreshSessions(), 1500);
      } catch (error) { say(error.message); }
    }),
    button("Wiadomość", "", async () => {
      if (typeof Broadcast !== "undefined" && Broadcast.openFor) Broadcast.openFor(id);
    }),
    button("Zakończ", "session-action-danger", async () => {
      if (!window.confirm(`Zakończyć odtwarzanie „${sessionTitle(session)}” u ${session.username || "użytkownika"}?`)) return;
      say("Kończenie…");
      try {
        await post("/api/playback/terminate", { source: "silo", id });
        say("Zlecono zakończenie.");
        window.setTimeout(() => void refreshSessions(), 1500);
      } catch (error) { say(error.message); }
    }),
  );
  const wrap = elementWithClass("div", "session-controls");
  wrap.append(bar, note);
  return wrap;
}

function selectablePlaybackCard(card, session) {
  const target = playbackTarget(session);
  const shell = elementWithClass("div", "session-selectable");
  shell.dataset.playbackKey = target?.key || "";
  const label = elementWithClass("label", "session-selection");
  const checkbox = document.createElement("input");
  checkbox.type = "checkbox";
  checkbox.setAttribute("aria-label", `Zaznacz ${sessionTitle(session)} (${session.username || "użytkownik"})${target ? "" : " (zatrzymanie niedostępne)"}`);
  label.title = target ? "Zaznacz sesję" : "Zatrzymanie niedostępne";
  checkbox.addEventListener("change", () => {
    if (!target) return;
    if (checkbox.checked) selectedPlayback.add(target.key);
    else selectedPlayback.delete(target.key);
    updatePlaybackSelection();
  });
  label.append(checkbox);
  const feedback = elementWithClass("div", "session-stop-status");
  feedback.setAttribute("role", "status");
  card.querySelector(".session-copy").append(feedback);
  shell.append(label, card);
  return shell;
}

function createSessionCard(session) {
  const card = elementWithClass("article", `session-card${session.is_paused ? " paused" : ""}`);
  card.dataset.source = session.source || "silo";
  const poster = elementWithClass("div", "poster");
  if (session.poster_url) {
    const image = document.createElement("img");
    image.src = session.poster_url;
    image.alt = "";
    image.loading = "lazy";
    image.decoding = "async";
    image.addEventListener("load", () => {
      const backdrop = elementWithClass("div", "session-backdrop");
      const artwork = document.createElement("img");
      artwork.src = image.currentSrc || image.src;
      artwork.alt = "";
      backdrop.setAttribute("aria-hidden", "true");
      backdrop.append(artwork);
      card.prepend(backdrop);
    }, { once: true });
    image.addEventListener("error", () => {
      image.remove();
      poster.prepend(playbackIcon("poster-fallback"));
    }, { once: true });
    poster.append(image);
  } else {
    poster.append(playbackIcon("poster-fallback"));
  }
  if (session.is_paused) {
    poster.append(elementWithClass("span", "pause-overlay", "Ⅱ"));
  }

  const copy = elementWithClass("div", "session-copy");
  copy.append(
    elementWithClass("div", "session-title", sessionTitle(session)),
    elementWithClass("div", "session-subtitle", sessionSubtitle(session)),
  );

  const tags = elementWithClass("div", "session-tags");
  tags.classList.add("silo-session-tags");
  if (session.is_jellyfin_client === true) addTag(tags, "JF", "session-source tag-jellyfin");
  const method = String(session.effective_play_method || session.play_method || "unknown").toLowerCase();
  addTag(tags, humanize(method), method.includes("transcode") || method === "audio" ? "tag-transcode" : "tag-method");
  const videoDecision = String(session.video_decision || session.play_method || "").trim().toLowerCase();
  const accelerator = String(session.transcode_hw_accel || "").trim().toLowerCase();
  if (videoDecision === "transcode" && accelerator && !["none", "auto", "unknown", "software"].includes(accelerator)) {
    addTag(tags, `HW ${accelerator === "videotoolbox" ? "VideoToolbox" : accelerator.toUpperCase()}`, "tag-hardware");
  }
  const details = playbackDetails(session);
  addTag(tags, details.resolution, "session-resolution");
  addTag(tags, details.toneMap, "session-tonemap");
  addTag(tags, details.audio, "session-audio");
  addTag(tags, fileBitrateLabel(session.source_bitrate_kbps), "session-bitrate");
  const bitrateTag = tags.querySelector(".session-bitrate");
  if (bitrateTag) bitrateTag.title = `Bitrate pliku źródłowego: ${bitrateTag.textContent}`;
  addTag(tags, session.client_label || session.client_name, "session-client");
  copy.append(tags);

  const duration = Number(session.file_duration);
  const position = Number(session.position_seconds);
  if (duration > 0 && position >= 0) {
    const track = elementWithClass("div", "progress-track");
    const fill = elementWithClass("div", "progress-fill");
    fill.style.width = `${Math.min(100, Math.max(0, (position / duration) * 100))}%`;
    track.append(fill);
    copy.append(track);
  }
  // Play state and position, e.g. "▶ Odtwarzanie · 12:34 / 45:10"; the time advances every 5 s.
  const progress = elementWithClass("div", "session-progress");
  const playState = elementWithClass("span", `session-state ${session.is_paused ? "is-paused" : "is-playing"}`, session.is_paused ? "Ⅱ Pauza" : "▶ Odtwarzanie");
  progress.append(playState);
  if (duration > 0 && position >= 0) {
    const time = elementWithClass("span", "session-progress-time");
    time.dataset.position = String(position);
    time.dataset.duration = String(duration);
    time.dataset.paused = session.is_paused ? "1" : "";
    const updated = Date.parse(session.position_updated_at || "");
    if (Number.isFinite(updated)) time.dataset.updated = String(updated);
    progress.append(time);
    tickProgress(time, copy.querySelector(".progress-fill"));
  }
  copy.append(progress);
  if (session.session_id && (session.source || "silo") === "silo") copy.append(sessionActions(session));

  const account = session.username || `Użytkownik ${session.user_id || ""}`.trim();
  // Account first, then the profile watching, as in the history: "Kamil (Marta)".
  const profile = session.profile_name || "";
  const footer = elementWithClass("div", "session-footer");
  // Start time and the estimated end time stack on the right,
  // centred as one block against the avatar and username.
  const when = elementWithClass("div", "session-when");
  when.append(elementWithClass("span", "session-time", `Start ${relativeTime(session.started_at)}`));
  const ends = PlaybackTime.endTime(session);
  if (ends) {
    const endsLabel = document.createElement("time");
    endsLabel.className = "session-ends";
    endsLabel.dateTime = ends.toISOString();
    endsLabel.textContent = `Koniec ${PlaybackTime.formatClock(ends)}`;
    endsLabel.title = `Szacowany koniec: ${ends.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"), { dateStyle: "medium", timeStyle: "short" })}`;
    when.append(endsLabel);
  }
  const user = elementWithClass("span", "session-user", account);
  // The profile part follows the "Profil" card setting.
  if (profile && profile !== account) user.append(" ", elementWithClass("span", "session-profile", `(${profile})`));
  footer.append(
    elementWithClass("span", "avatar", account.charAt(0).toUpperCase() || "?"),
    user,
    when,
  );
  copy.append(footer);
  card.append(poster, copy);
  return selectablePlaybackCard(card, session);
}

function showSessions(payload) {
  const sessions = Array.isArray(payload) ? payload : [];
  state.sessions = sessions;
  elements.sessionCount.textContent = PL.count(sessions.length, ["strumień", "strumienie", "strumieni"]);
  elements.playingBadge.textContent = sessions.length > 99 ? "99+" : String(sessions.length);
  elements.playingBadge.setAttribute("aria-label", `Aktywne strumienie: ${sessions.length}`);
  elements.playingBadge.hidden = sessions.length === 0;
  const activeKeys = new Set(sessions.map(playbackTarget).filter(Boolean).map(target => target.key));
  for (const key of selectedPlayback) if (!activeKeys.has(key)) selectedPlayback.delete(key);
  elements.sessions.replaceChildren();
  updatePlaybackSelection();
  if (sessions.length === 0) {
    const empty = elementWithClass("div", "empty-state");
    empty.append(
      playbackIcon("empty-icon"),
      elementWithClass("strong", "", state.sessionsOK === false ? "Stan odtwarzania niepełny" : "Teraz nic nie jest odtwarzane"),
      elementWithClass("span", "", state.sessionsOK === false ? "Czekam na ponowne połączenie z Silo." : "Aktywne sesje pojawią się automatycznie."),
    );
    elements.sessions.append(empty);
    renderNodes();
    return;
  }
  for (const session of sessions) {
    elements.sessions.append(createSessionCard(session));
  }
  updatePlaybackSelection();
  renderNodes();
}

function formatMbps(kbps) {
  const value = Number(kbps);
  if (!Number.isFinite(value) || value <= 0) return "0 Mbps";
  if (value < 1000) return `${Math.round(value)} kbps`;
  return `${(value / 1000).toFixed(1)} Mbps`;
}

function nodeRouteCount(node) {
  const key = node.type === "proxy" ? "routing_egress_node_id" : "routing_execution_node_id";
  return state.sessions.filter((session) => session[key] != null && String(session[key]) === String(node.id)).length;
}

function nodeResourceSummary(node) {
  const system = node.last_stats?.system;
  const values = [];
  if (Number.isFinite(Number(system?.cpu_pct))) values.push(`CPU ${Math.round(Number(system.cpu_pct))}%`);
  const used = Number(system?.mem_used_mb);
  const total = Number(system?.mem_total_mb);
  if (total > 0) values.push(`RAM ${Math.round((used / total) * 100)}%`);
  const gpu = Array.isArray(node.last_stats?.gpu) ? node.last_stats.gpu : [];
  const gpuBusy = gpu
    .flatMap((device) => [device.total_busy_pct, device.video_busy_pct, device.render_busy_pct])
    .map(Number)
    .filter(Number.isFinite);
  if (gpuBusy.length > 0) values.push(`GPU ${Math.round(Math.max(...gpuBusy))}%`);
  return values.join(" · ") || "Brak pomiaru zasobów";
}

function nodeStatus(node) {
  if (!node.enabled) return { label: "Wyłączony", className: "node-disabled" };
  const checked = Date.parse(node.last_health_check);
  if (!Number.isFinite(checked) || Date.now() - checked > 45_000 || checked > Date.now() + 5_000 || typeof node.healthy !== "boolean") return { label: "Nieznany", className: "node-disabled" };
  if (!node.healthy) return { label: "Niesprawny", className: "node-unhealthy" };
  return { label: "Sprawny", className: "node-healthy" };
}

function createNodeCard(node) {
  const card = elementWithClass("article", "node-card");
  card.dataset.nodeId = String(node.id);
  const header = elementWithClass("div", "node-header");
  const identity = elementWithClass("div", "node-identity");
  identity.append(
    elementWithClass("strong", "node-name", node.name || `Węzeł ${node.id}`),
    elementWithClass("span", "node-role", humanize(node.type || "Węzeł")),
  );
  const status = nodeStatus(node);
  const statusElement = elementWithClass("span", `node-status ${status.className}`, status.label);
  header.append(identity, statusElement);

  const routed = nodeRouteCount(node);
  const route = elementWithClass("div", "node-route");
  route.append(
    elementWithClass("strong", "node-route-value", String(routed)),
    elementWithClass(
      "span",
      "node-route-label",
      `${PL.form(routed, ["strumień", "strumienie", "strumieni"])} ${node.type === "proxy" ? PL.form(routed, ["wysyłany", "wysyłane", "wysyłanych"]) : PL.form(routed, ["wykonywany", "wykonywane", "wykonywanych"])}`,
    ),
  );

  const jobs = Number(node.active_jobs) || 0;
  const maxJobs = Number(node.max_jobs) > 0 ? Number(node.max_jobs) : null;
  const stats = elementWithClass("div", "node-stats");
  const statValues = [
    ["Zadania", maxJobs ? `${jobs}/${maxJobs}` : String(jobs)],
    ["Ruch wychodzący", formatMbps(node.egress_kbps)],
    ["Sprawdzono", relativeTime(node.last_health_check)],
  ];
  if (node.type === "transcode") {
    statValues.push(["Akcelerator", String(node.capabilities?.resolved || "none").toUpperCase()]);
  }
  for (const [label, value] of statValues) {
    const stat = elementWithClass("div", `node-stat node-stat-${label.toLowerCase()}`);
    stat.append(elementWithClass("span", "node-stat-label", label), elementWithClass("strong", "", value));
    stats.append(stat);
  }

  card.append(header, route, stats);
  const preparations = createNodePreparations(node);
  if (preparations) card.append(preparations);
  card.append(elementWithClass("div", "node-resources", nodeResourceSummary(node)));
  if (state.metricsAvailable) {
    card.append(createNodeHistory(node));
    void loadNodeHistory(node);
  }
  if (typeof NodeJobs !== "undefined") card.append(NodeJobs.section(node));
  return card;
}

// Offline-download encodes running on this node: file, source and target
// codecs, progress, time left and the size change.
function createNodePreparations(node) {
  if (typeof Preparations === "undefined") return null;
  const jobs = Preparations.forNode(node.id);
  if (!jobs.length) return null;
  const wrapper = elementWithClass("section", "node-preps");
  wrapper.append(elementWithClass("h3", "node-preps-heading", `Przygotowanie pobrań · ${jobs.length}`));
  const list = elementWithClass("ol", "prep-list");
  list.append(...jobs.map(job => Preparations.card(job)));
  wrapper.append(list);
  return wrapper;
}

function refreshNodePreparations() {
  for (const node of state.nodes) {
    const card = elements.nodes.querySelector(`.node-card[data-node-id="${CSS.escape(String(node.id))}"]`);
    if (!card) continue;
    const next = createNodePreparations(node);
    const current = card.querySelector(".node-preps");
    if (current && next) current.replaceWith(next);
    else if (current) current.remove();
    else if (next) card.querySelector(".node-stats")?.after(next);
  }
}

window.addEventListener("preparations-change", refreshNodePreparations);

function renderNodes() {
  const nodes = [...state.nodes].sort(
    (left, right) => String(left.type).localeCompare(String(right.type)) || String(left.name).localeCompare(String(right.name)),
  );
  const enabled = nodes.filter((node) => node.enabled);
  const healthy = enabled.filter((node) => nodeStatus(node).label === "Sprawny").length;
  const transcodeJobs = nodes
    .filter((node) => String(node.type).toLowerCase() === "transcode")
    .reduce((total, node) => total + Math.max(0, Number(node.active_jobs) || 0), 0);
  elements.nodesBadge.textContent = transcodeJobs > 99 ? "99+" : String(transcodeJobs);
  elements.nodesBadge.setAttribute(
    "aria-label",
    `Aktywne transkodowania: ${transcodeJobs}`,
  );
  elements.nodesBadge.hidden = transcodeJobs === 0;
  elements.nodeSummary.textContent = nodes.length === 0
    ? "Brak zdalnych węzłów"
    : `sprawne: ${healthy}/${enabled.length}`;
  elements.nodes.replaceChildren();
  if (nodes.length === 0) {
    const empty = elementWithClass("div", "empty-state");
    empty.append(
      elementWithClass("strong", "", "Brak zdalnych węzłów strumieniowania"),
      elementWithClass("span", "", "Odtwarzanie działa na hoście API Silo."),
    );
    elements.nodes.append(empty);
    return;
  }
  for (const node of nodes) elements.nodes.append(createNodeCard(node));
}

function showNodes(payload) {
  state.nodes = Array.isArray(payload) ? payload : [];
  renderNodes();
}

async function fetchJSON(path) {
  const response = await fetch(path, { cache: "no-store", headers: { Accept: "application/json" }, signal: AbortSignal.timeout(10_000) });
  if (!response.ok) throw new Error(`${path} zwróciło ${response.status}`);
  return response.json();
}

async function loadResourceHistory() {
  const samples = await fetchJSON("/api/history");
  if (!Array.isArray(samples)) return;
  const cpu = [];
  const memory = [];
  const network = [];
  const optionalNumber = (value) => value === null || value === undefined || !Number.isFinite(Number(value))
    ? null
    : Number(value);
  for (const sample of samples) {
    const timestamp = Number(sample.t);
    if (!Number.isFinite(timestamp)) continue;
    appendSample(cpu, {
      t: timestamp,
      value: optionalNumber(sample.cpu_pct) === null ? null : validPercent(Number(sample.cpu_pct)),
    });
    appendSample(memory, {
      t: timestamp,
      value: optionalNumber(sample.mem_pct) === null ? null : validPercent(Number(sample.mem_pct)),
    });
    appendSample(network, {
      t: timestamp,
      download: optionalNumber(sample.net_rx_bps),
      upload: optionalNumber(sample.net_tx_bps),
    });
  }
  state.cpu = cpu;
  state.memory = memory;
  state.network = network;
  const latestNetwork = network.findLast((sample) => sample.download !== null || sample.upload !== null);
  state.freshness.network = latestNetwork?.t || null;
  if (latestNetwork) {
    setLiveNetworkReadout(
      formatBandwidth(latestNetwork.download),
      formatBandwidth(latestNetwork.upload),
      "Przepustowość systemu",
    );
  }
  redrawCharts();
}

function optionalMetric(value) {
  return value === null || value === undefined || !Number.isFinite(Number(value)) ? null : Number(value);
}

async function fetchMetrics(source, range) {
  const response = await fetch(`/api/metrics?source=${encodeURIComponent(source)}&range=${encodeURIComponent(range)}`, {
    cache: "no-store",
    headers: { Accept: "application/json" },
    signal: AbortSignal.timeout(10_000),
  });
  if (response.status === 503) {
    state.metricsAvailable = false;
    renderRangePickers();
    throw new Error("Historia zasobów jest wyłączona");
  }
  if (!response.ok) throw new Error(`/api/metrics returned ${response.status}`);
  const payload = await response.json();
  return Array.isArray(payload?.samples) ? payload.samples.filter((sample) => Number.isFinite(Number(sample.t))) : [];
}

async function loadRangeHistory(force = false) {
  if (state.range === "live" || state.rangeInFlight) return;
  if (!force && state.rangeData?.range === state.range && Date.now() - state.rangeLoadedAt < RANGE_REFRESH_MS) return;
  const range = state.range;
  state.rangeInFlight = true;
  try {
    const samples = await fetchMetrics("host", range);
    if (range !== state.range) return;
    state.rangeData = {
      range,
      cpu: samples.map((sample) => ({ t: Number(sample.t), value: optionalMetric(sample.cpu_pct) === null ? null : validPercent(Number(sample.cpu_pct)) })),
      memory: samples.map((sample) => ({ t: Number(sample.t), value: optionalMetric(sample.mem_pct) === null ? null : validPercent(Number(sample.mem_pct)) })),
      network: samples.map((sample) => ({ t: Number(sample.t), download: optionalMetric(sample.net_rx_bps), upload: optionalMetric(sample.net_tx_bps) })),
    };
    state.rangeLoadedAt = Date.now();
    redrawCharts();
  } finally {
    state.rangeInFlight = false;
  }
}

function renderRangePickers() {
  for (const picker of document.querySelectorAll(".range-picker")) {
    picker.hidden = !state.metricsAvailable;
    let select = picker.querySelector("select");
    if (!select) {
      select = elementWithClass("select", "range-select", "");
      select.setAttribute("aria-label", "Zakres wykresu");
      for (const [key, label] of CHART_RANGES) {
        const option = document.createElement("option");
        option.value = key;
        option.textContent = label;
        select.append(option);
      }
      select.addEventListener("change", () => void selectChartRange(select.value));
      picker.append(select);
    }
    select.value = state.range;
  }
}

async function selectChartRange(range) {
  if (range === state.range) return;
  state.range = range;
  try {
    window.localStorage.setItem(CHART_RANGE_KEY, range);
  } catch {
    // Remembering the range is only a convenience.
  }
  renderRangePickers();
  for (const svg of chartViews.keys()) stopScrub(svg);
  redrawCharts();
  renderNodes();
  try {
    await loadRangeHistory(true);
  } catch {
    redrawCharts();
  }
}

function nodeHistoryRange() {
  return state.range === "live" ? "1h" : state.range;
}

async function loadNodeHistory(node) {
  const id = String(node.id);
  const range = nodeHistoryRange();
  const cached = state.nodeHistory.get(id);
  if (!state.metricsAvailable || cached?.loading || (cached?.range === range && Date.now() - cached.loadedAt < RANGE_REFRESH_MS)) return;
  state.nodeHistory.set(id, { ...cached, loading: true });
  try {
    const samples = await fetchMetrics(`node:${id}`, range);
    state.nodeHistory.set(id, { range, samples, loadedAt: Date.now(), loading: false });
  } catch {
    state.nodeHistory.set(id, { ...cached, loading: false, loadedAt: Date.now() });
    return;
  }
  const chart = elements.nodes.querySelector(`.node-card[data-node-id="${CSS.escape(id)}"] .node-history`);
  if (chart) chart.replaceWith(createNodeHistory(node));
}

const NODE_SERIES = [
  ["cpu_pct", "CPU", "--cpu"],
  ["mem_pct", "RAM", "--ram"],
  ["gpu_pct", "GPU", "--download"],
];

// createNodeHistory draws CPU, RAM and GPU for the selected range, with red
// marks along the bottom where the node was unhealthy or unreachable.
function createNodeHistory(node) {
  const wrapper = elementWithClass("div", "node-history");
  const range = nodeHistoryRange();
  const history = state.nodeHistory.get(String(node.id));
  const legend = elementWithClass("div", "node-history-legend");
  for (const [, label, token] of NODE_SERIES) {
    const item = elementWithClass("span", "node-history-key", label);
    item.style.setProperty("--key-color", `var(${token})`);
    legend.append(item);
  }
  legend.append(elementWithClass("span", "node-history-range", `Ostatnie ${range}`));
  const svg = svgElement("svg", { class: "node-chart", viewBox: "0 0 600 170", preserveAspectRatio: "none", role: "img", "aria-label": `${node.name || "Węzeł"}: CPU, RAM i GPU z ostatnich ${range}` });
  for (const value of [0, 50, 100]) {
    const y = 170 - (value / 100) * 170;
    svg.append(svgElement("line", { x1: 0, y1: y, x2: 600, y2: y, class: value === 0 ? "chart-grid chart-baseline" : "chart-grid" }));
  }
  const samples = history?.range === range ? history.samples : [];
  const now = Date.now();
  const start = now - rangeSpan(range);
  for (const [key, , token] of NODE_SERIES) {
    const color = MonitorPreferences.color(token);
    const points = samples.map((sample) => {
      const value = optionalMetric(sample[key]);
      return { t: Number(sample.t), value: value === null ? null : validPercent(value) };
    });
    for (const segment of seriesPaths(points, now, start)) {
      svg.append(svgElement("path", { d: smoothPath(segment), class: "chart-line", stroke: color }));
    }
  }
  const step = samples.length > 1 ? Math.max(1, Number(samples[1].t) - Number(samples[0].t)) : 60_000;
  for (const sample of samples) {
    const healthy = optionalMetric(sample.healthy);
    if (healthy === null || healthy >= 0.5) continue;
    const x = ((Number(sample.t) - start) / Math.max(1, now - start)) * 600;
    const width = Math.max(2, (step / Math.max(1, now - start)) * 600);
    svg.append(svgElement("rect", { x, y: 162, width, height: 8, class: "node-chart-down" }));
  }
  wrapper.append(legend, svg);
  if (!samples.length) wrapper.append(elementWithClass("p", "node-history-empty", history?.loading === false ? "Brak historii" : "Ładowanie historii"));
  return wrapper;
}

function noteSuccess() {
  state.lastSuccessAt = new Date();
  if (elements.updatedLabel) elements.updatedLabel.textContent = formatUpdatedTime(state.lastSuccessAt);
}

function updateConnection() {
  const now = Date.now();
  const networkAge = now - (state.freshness.network || 0);
  const networkStale = networkAge > 15_000 || networkAge < -5_000 || !navigator.onLine;
  document.getElementById("network-freshness").hidden = !networkStale;
  document.querySelector(".network-panel").classList.toggle("stale-data", networkStale);
  const nodesByID = new Map(state.nodes.map(node => [String(node.id), node]));
  for (const card of elements.nodes.children) {
    const node = nodesByID.get(card.dataset.nodeId);
    const indicator = node && card.querySelector(".node-status");
    if (indicator) {
      const status = nodeStatus(node);
      indicator.textContent = status.label;
      indicator.className = `node-status ${status.className}`;
      card.classList.toggle("stale-data", status.label === "Nieznany");
    }
  }
  if (state.nodesOK && state.nodes.length) {
    const enabled = state.nodes.filter(node => node.enabled);
    elements.nodeSummary.textContent = `sprawne: ${enabled.filter(node => nodeStatus(node).label === "Sprawny").length}/${enabled.length}`;
  }
  const statuses = [];
  for (const [source, label, ok, maxAge] of [
    ["resources", "System", state.resourceOK, 15_000],
    ["silo", "Silo", state.sessionsOK, 35_000],
    ["nodes", "Węzły", state.nodesOK, 35_000],
  ]) {
    const node = document.getElementById(`${source}-freshness`);
    const enabled = true;
    const stamp = state.freshness[source];
    const age = stamp ? now - stamp : null;
    const stale = ok === false || age === null || age > maxAge || age < -5_000 || !navigator.onLine;
    node.hidden = !enabled || !stale;
    node.textContent = stale ? `${label}: ${ok === false || !navigator.onLine ? "niedostępne" : age === null ? "oczekiwanie na dane" : "dane nieaktualne"}` : "";
    node.classList.toggle("is-stale", stale);
    if (enabled) statuses.push(!stale && ok === true);
    if (source === "resources") document.querySelector(".resource-section").classList.toggle("stale-data", stale);
    if (source === "nodes") elements.nodes.classList.toggle("stale-data", stale);
    if (source === "silo") {
      for (const card of elements.sessions.children) {
        if (card.dataset.source === source) card.classList.toggle("stale-data", stale);
      }
    }
  }
  if (statuses.every((status) => status === true)) setConnection("live", "Na żywo");
  else if (statuses.every((status) => status === false)) setConnection("offline", "Rozłączono");
  else if (statuses.some((status) => status === false)) setConnection("degraded", "Częściowo");
  else setConnection("waiting", "Łączenie");
}

function showProcesses(payload) {
  const list = document.getElementById("cpu-process-list");
  list.replaceChildren();
  const sampledAt = Date.parse(payload?.sampled_at);
  if (!payload?.available || !Number.isFinite(sampledAt) || Math.abs(Date.now() - sampledAt) > 15_000 || !Array.isArray(payload.processes)) {
    list.textContent = "Metryki procesów niedostępne";
    return;
  }
  for (const process of payload.processes.slice(0, 3)) {
    if (!Number.isFinite(process.cpu_pct)) continue;
    const row = elementWithClass("div", "cpu-process-row");
    row.append(elementWithClass("span", "", process.name || "Nieznany"), elementWithClass("span", "", `${process.cpu_pct.toFixed(1)}%`));
    list.append(row);
  }
  if (!list.childElementCount) list.textContent = "Metryki procesów niedostępne";
  return Number.isFinite(payload.cpu_pct) ? payload : null;
}

let buildRefreshAt = 0;
let buildPending = false;
async function refreshBuild() {
  if (buildPending || Date.now() < buildRefreshAt) return;
  buildPending = true;
  const label = document.getElementById("server-build");
  try {
    const info = await fetchJSON("/api/build");
    const build = Number.isSafeInteger(info?.build_number) && info.build_number > 0 ? `Build ${info.build_number}` : "";
    const revision = typeof info?.revision === "string" && /^[a-f0-9]{7,64}$/i.test(info.revision) ? `Rewizja ${info.revision.slice(0, 8)}` : "";
    label.textContent = info?.available && (build || revision) ? `${build || revision}${info.dirty ? " (zmodyfikowana)" : ""}` : "Wersja niedostępna";
    buildRefreshAt = Date.now() + 300_000;
  } catch {
    label.textContent = "Wersja niedostępna";
    buildRefreshAt = Date.now() + 60_000;
  } finally { buildPending = false; }
}

async function refreshResources() {
  if (state.resourceInFlight || document.visibilityState !== "visible") return;
  void refreshBuild();
  state.resourceInFlight = true;
  try {
    const [resources, history, processes] = await Promise.allSettled([
      fetchJSON("/api/resources"),
      loadResourceHistory(),
      fetchJSON("/api/processes"),
      loadRangeHistory(),
    ]);
    const hostCPU = showProcesses(processes.status === "fulfilled" ? processes.value : null);
    if (resources.status === "rejected") throw resources.reason;
    const sampledAt = Date.parse(resources.value?.sampled_at);
    if (!resources.value?.available || !resources.value.system || !Number.isFinite(sampledAt)) throw new Error("Pomiar niedostępny");
    state.freshness.resources = sampledAt;
    showResourceSample(resources.value, hostCPU);
    if (history.status === "rejected") renderNetworkChart();
    state.resourceOK = true;
    noteSuccess();
  } catch {
    recordResourceGap();
    elements.resourceMessage.hidden = false;
    elements.resourceMessage.textContent = "Nie udało się odświeżyć danych o zasobach. Pokazuję ostatni pomiar.";
    state.resourceOK = false;
  } finally {
    state.resourceInFlight = false;
    updateConnection();
  }
}

async function refreshSessions() {
  if (state.sessionInFlight || document.visibilityState !== "visible") return;
  state.sessionInFlight = true;
  PlaybackActivity.refresh();
  try {
    const [sessions, nodes] = await Promise.allSettled([
      fetchJSON("/api/sessions").then(payload => {
        if (!Array.isArray(payload)) throw new Error("Nieprawidłowe sesje Silo");
        return payload;
      }),
      fetchJSON("/api/nodes").then(payload => {
        if (!Array.isArray(payload)) throw new Error("Nieprawidłowe dane węzłów");
        return payload;
      }),
    ]);
    state.sessionsOK = sessions.status === "fulfilled";
    state.nodesOK = nodes.status === "fulfilled";
    if (state.sessionsOK) state.freshness.silo = Date.now();
    if (state.nodesOK) state.freshness.nodes = Date.now();
    const messages = [];
    if (!state.sessionsOK) messages.push("Odtwarzanie Silo jest niedostępne.");
    elements.sessionMessage.textContent = messages.join(" ");
    elements.sessionMessage.hidden = messages.length === 0;
    showSessions([
      ...(state.sessionsOK ? sessions.value.map(session => ({ ...session, source: "silo" })) : []),
    ]);
    if (nodes.status === "fulfilled") showNodes(nodes.value);
    else {
      elements.nodeSummary.textContent = "Niedostępne";
      elements.nodes.replaceChildren(elementWithClass("div", "empty-state", "Nie udało się odświeżyć stanu węzłów."));
    }
    if (state.sessionsOK || state.nodesOK) noteSuccess();
  } finally {
    state.sessionInFlight = false;
    updateConnection();
  }
}

async function refreshAll() {
  if (elements.refreshButton) elements.refreshButton.disabled = true;
  await Promise.all([refreshResources(), refreshSessions()]);
  if (elements.refreshButton) elements.refreshButton.disabled = false;
}

function startPolling() {
  stopPolling();
  state.resourceTimer = window.setInterval(refreshResources, RESOURCE_POLL_INTERVAL_MS);
  state.sessionTimer = window.setInterval(refreshSessions, SESSION_POLL_INTERVAL_MS);
  state.freshnessTimer = window.setInterval(updateConnection, 1_000);
}

function stopPolling() {
  if (state.freshnessTimer !== null) window.clearInterval(state.freshnessTimer);
  state.freshnessTimer = null;
  if (state.resourceTimer !== null) window.clearInterval(state.resourceTimer);
  if (state.sessionTimer !== null) window.clearInterval(state.sessionTimer);
  state.resourceTimer = null;
  state.sessionTimer = null;
}

document.addEventListener("visibilitychange", async () => {
  if (document.visibilityState === "visible") {
    updateConnection();
    for (const svg of chartViews.keys()) stopScrub(svg);
    await nextPaint();
    try {
      await loadResourceHistory();
    } catch {
      redrawCharts();
    }
    await refreshAll();
    startPolling();
  } else stopPolling();
});

window.addEventListener("pageshow", async () => {
  await nextPaint();
  redrawCharts();
});
window.addEventListener("resize", () => window.requestAnimationFrame(redrawCharts));
window.addEventListener("monitor-theme-change", () => window.requestAnimationFrame(redrawCharts));
window.addEventListener("monitor-settings-change", event => {
  if ([2, 3, 4, 5].includes(event.detail?.chartMinutes)) state.chartMinutes = event.detail.chartMinutes;
  window.requestAnimationFrame(() => {
    for (const svg of chartViews.keys()) stopScrub(svg);
    redrawCharts();
  });
});

window.addEventListener("online", () => void refreshAll());
window.addEventListener("offline", () => setConnection("offline", "Offline"));
elements.refreshButton?.addEventListener("click", () => void refreshAll());
for (const button of elements.tabButtons) {
  button.addEventListener("click", () => setView(button.dataset.tab));
}

setupChartScrubbing(elements.cpuChart, elements.cpuValue, elements.cpuDetail);
setupChartScrubbing(elements.ramChart, elements.ramValue, elements.ramDetail);
setupNetworkChartScrubbing();
renderRangePickers();
renderChart(elements.cpuChart, chartSeries("cpu"), MonitorPreferences.color("--cpu"), elements.cpuRangeStart);
renderChart(elements.ramChart, chartSeries("memory"), MonitorPreferences.color("--ram"), elements.ramRangeStart);
renderNetworkChart();

async function initialize() {
  try {
    await loadResourceHistory();
  } catch {
    // The current resource endpoint still provides a usable live view.
  }
  await refreshAll();
  startPolling();
}

void initialize();