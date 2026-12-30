"use strict";

// Stats tab: Silo watch statistics, an overview and a page per
// person. Data comes from /api/stats and /api/stats/users; charts are plain SVG.
const MonitorStats = (() => {
  const root = document.getElementById("stats-root");
  if (!root) return null;

  // Validated with the dataviz palette checker against the card surface.
  // Series colours come from the theme (checked for colourblind separation).
  const COLORS = {};
  function readColors() {
    const color = MonitorPreferences.color;
    Object.assign(COLORS, { series: color("--series-1"), transcode: color("--series-2"), direct_play: color("--series-3"), direct_stream: color("--series-1") });
  }
  readColors();
  const METHOD_LABELS = { direct_play: "Odtwarzanie bezpośrednie", direct_stream: "Strumień bezpośredni", transcode: "Transkodowanie" };
  const RANGES = [["7d", "Tydzień"], ["30d", "Miesiąc"], ["365d", "Rok"], ["all", "Wszystko"]];
  const WEEKDAYS = ["pon", "wt", "śr", "czw", "pt", "sob", "nd"];
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";

  const state = { renaming: false, renameDraft: "", renameError: "", renameSaving: false, people: [], notice: "", view: "overview", range: "7d", source: "all", person: null, profile: "", title: null, titleFrom: null, titleData: null, data: null, users: null, libraries: null, sort: "viewings", query: "", loading: false, error: "" };
  let request = 0;

  function make(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = text;
    return node;
  }

  function svg(tag, attributes = {}) {
    const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [key, value] of Object.entries(attributes)) node.setAttribute(key, value);
    return node;
  }

  // Unique ids for the gradients each chart defines.
  let gradientCount = 0;
  function gradient(chart, color, top, stops = [[0, top], [1, 0]]) {
    const id = `stats-gradient-${++gradientCount}`;
    const defs = chart.querySelector("defs") || chart.insertBefore(svg("defs"), chart.firstChild);
    const fill = svg("linearGradient", { id, x1: 0, y1: 0, x2: 0, y2: 1 });
    for (const [offset, opacity] of stops) fill.append(svg("stop", { offset, "stop-color": color, "stop-opacity": opacity }));
    defs.append(fill);
    return `url(#${id})`;
  }

  // A smooth path through the points that never overshoots them
  // (monotone cubic, Fritsch–Carlson), so a count never dips below zero.
  function smoothPath(points) {
    if (points.length < 3) return points.map(([px, py], index) => `${index ? "L" : "M"}${px.toFixed(1)},${py.toFixed(1)}`).join("");
    const n = points.length;
    const slopes = [];
    for (let i = 0; i < n - 1; i++) slopes.push((points[i + 1][1] - points[i][1]) / (points[i + 1][0] - points[i][0]));
    const tangents = [slopes[0]];
    for (let i = 1; i < n - 1; i++) tangents.push(slopes[i - 1] * slopes[i] <= 0 ? 0 : (slopes[i - 1] + slopes[i]) / 2);
    tangents.push(slopes[n - 2]);
    for (let i = 0; i < n - 1; i++) {
      if (slopes[i] === 0) { tangents[i] = tangents[i + 1] = 0; continue; }
      const a = tangents[i] / slopes[i], b = tangents[i + 1] / slopes[i], h = a * a + b * b;
      if (h > 9) { const t = 3 / Math.sqrt(h); tangents[i] = t * a * slopes[i]; tangents[i + 1] = t * b * slopes[i]; }
    }
    let d = `M${points[0][0].toFixed(1)},${points[0][1].toFixed(1)}`;
    for (let i = 0; i < n - 1; i++) {
      const [x0, y0] = points[i], [x1, y1] = points[i + 1], dx = (x1 - x0) / 3;
      d += `C${(x0 + dx).toFixed(1)},${(y0 + tangents[i] * dx).toFixed(1)} ${(x1 - dx).toFixed(1)},${(y1 - tangents[i + 1] * dx).toFixed(1)} ${x1.toFixed(1)},${y1.toFixed(1)}`;
    }
    return d;
  }

  const PLURALS = {
    device: ["urządzenie", "urządzenia", "urządzeń"], episode: ["odcinek", "odcinki", "odcinków"], play: ["odtworzenie", "odtworzenia", "odtworzeń"],
    viewing: ["pełne obejrzenie", "pełne obejrzenia", "pełnych obejrzeń"],
    rewatch: ["powtórka", "powtórki", "powtórek"], stream: ["strumień", "strumienie", "strumieni"], title: ["tytuł", "tytuły", "tytułów"], transcode: ["transkodowanie", "transkodowania", "transkodowań"],
  };

  function plural(count, word) {
    const forms = PLURALS[word];
    return forms ? `${Number(count).toLocaleString((globalThis.I18N_LOCALE || "pl-PL"))} ${PL.form(count, forms)}` : `${Number(count).toLocaleString((globalThis.I18N_LOCALE || "pl-PL"))} ${word}`;
  }

  function duration(seconds) {
    const total = Math.round(Math.max(0, Number(seconds) || 0) / 60);
    // Compact so a tile's figure fits on one line: "23h 29m", "2d 4h", "45m".
    if (total >= 60 * 24) return `${Math.floor(total / 1440)}d ${Math.floor((total % 1440) / 60)}h`;
    if (total >= 60) return `${Math.floor(total / 60)}h ${total % 60}m`;
    return `${total}m`;
  }

  function relative(ms) {
    return ms ? TimeAgo.format(ms) : "Nigdy";
  }

  function bucketLabel(iso, bucket, long = false) {
    const date = new Date(iso);
    if (bucket === "month") return date.toLocaleDateString((globalThis.I18N_LOCALE || "pl-PL"), { month: "short", year: long ? "numeric" : "2-digit" });
    if (bucket === "week" && long) return `Tydzień od ${date.toLocaleDateString((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short" })}`;
    return date.toLocaleDateString((globalThis.I18N_LOCALE || "pl-PL"), long ? { weekday: "short", day: "numeric", month: "short" } : { day: "numeric", month: "short" });
  }

  function hourLabel(hour) {
    return new Date(2000, 0, 1, hour).toLocaleTimeString((globalThis.I18N_LOCALE || "pl-PL"), { hour: "numeric" });
  }

  function niceMax(value) {
    if (value <= 4) return Math.max(1, Math.ceil(value));
    const magnitude = 10 ** Math.floor(Math.log10(value));
    for (const step of [1, 2, 2.5, 5, 10]) if (step * magnitude >= value) return step * magnitude;
    return 10 * magnitude;
  }

  // A card with a title, optional legend, chart body and a hidden data table.
  function card(title, extraClass = "") {
    const node = make("section", `stats-card ${extraClass}`.trim());
    node.append(make("h3", "stats-card-title", title));
    return node;
  }

  // The table sits in a visually hidden div rather than being hidden itself:
  // a table ignores width: 1px, grows to its content and made the page scroll sideways.
  function dataTable(caption, headers, rows) {
    const holder = make("div", "visually-hidden");
    const table = make("table");
    holder.append(table);
    table.append(make("caption", "", caption));
    const head = make("tr");
    for (const header of headers) head.append(make("th", "", header));
    table.append(head);
    for (const row of rows) {
      const line = make("tr");
      for (const cell of row) line.append(make("td", "", String(cell)));
      table.append(line);
    }
    return holder;
  }

  // One chart reading stays pinned after a tap until the next tap outside it.
  let pinned = null;
  function pinTooltip(wrap, clear) {
    if (pinned && pinned.wrap !== wrap) pinned.clear();
    pinned = { wrap, clear };
  }
  document.addEventListener("pointerdown", event => {
    if (pinned && !pinned.wrap.contains(event.target)) {
      pinned.clear();
      pinned = null;
    }
  }, true);

  function tooltipLayer(wrap) {
    const tip = make("div", "stats-tooltip");
    tip.hidden = true;
    wrap.append(tip);
    return {
      show(x, y, lines) {
        tip.replaceChildren(...lines.map((line, index) => make(index === 0 ? "strong" : "span", "", line)));
        tip.hidden = false;
        const width = wrap.clientWidth;
        const tipWidth = tip.offsetWidth;
        tip.style.left = `${Math.min(Math.max(0, x - tipWidth / 2), Math.max(0, width - tipWidth))}px`;
        tip.style.top = `${Math.max(0, y - tip.offsetHeight - 10)}px`;
      },
      hide() { tip.hidden = true; },
    };
  }

  const PAD = { top: 10, right: 8, bottom: 22, left: 30 };

  function axes(chart, width, height, maxValue, labels, unit = "") {
    const plotHeight = height - PAD.top - PAD.bottom;
    for (const fraction of [0, 0.5, 1]) {
      const y = PAD.top + plotHeight * (1 - fraction);
      chart.append(svg("line", { x1: PAD.left, x2: width - PAD.right, y1: y, y2: y, class: "stats-grid" }));
      const label = svg("text", { x: PAD.left - 6, y: y + 3, "text-anchor": "end", class: "stats-axis" });
      label.textContent = `${Math.round(maxValue * fraction * 10) / 10}${fraction ? unit : ""}`;
      chart.append(label);
    }
    for (const { x, text, anchor } of labels) {
      const label = svg("text", { x, y: height - 6, "text-anchor": anchor || "middle", class: "stats-axis" });
      label.textContent = text;
      chart.append(label);
    }
  }

  // Line chart over time: one or two series sharing one axis.
  function lineChart(series, points, bucket, format, unit = "") {
    const wrap = make("div", "stats-chart");
    const width = Math.max(260, root.clientWidth - 34);
    const height = 170;
    const chart = svg("svg", { viewBox: `0 0 ${width} ${height}`, width: "100%", height, role: "img" });
    const maxValue = niceMax(Math.max(1, ...series.flatMap(item => points.map(point => item.value(point)))));
    const plotWidth = width - PAD.left - PAD.right;
    const plotHeight = height - PAD.top - PAD.bottom;
    const x = index => PAD.left + (points.length <= 1 ? plotWidth / 2 : (index / (points.length - 1)) * plotWidth);
    const y = value => PAD.top + plotHeight * (1 - value / maxValue);
    const tickCount = Math.min(points.length, width < 400 ? 3 : 5);
    const labels = [];
    for (let tick = 0; tick < tickCount; tick++) {
      const index = tickCount === 1 ? 0 : Math.round((tick / (tickCount - 1)) * (points.length - 1));
      labels.push({ x: x(index), text: bucketLabel(points[index].t, bucket), anchor: tick === 0 ? "start" : tick === tickCount - 1 ? "end" : "middle" });
    }
    axes(chart, width, height, maxValue, labels, unit);
    for (const item of series) {
      const coords = points.map((point, index) => [x(index), y(item.value(point))]);
      const path = smoothPath(coords);
      if (points.length > 1) {
        const fill = gradient(chart, item.color, series.length === 1 ? 0.38 : 0.16);
        chart.append(svg("path", { d: `${path}L${x(points.length - 1)},${y(0)}L${x(0)},${y(0)}Z`, fill, class: "stats-area" }));
      }
      chart.append(svg("path", { d: path, fill: "none", stroke: item.color, "stroke-width": 7, "stroke-opacity": 0.14, "stroke-linejoin": "round", "stroke-linecap": "round", class: "stats-glow" }));
      chart.append(svg("path", { d: path, fill: "none", stroke: item.color, "stroke-width": 2.5, "stroke-linejoin": "round", "stroke-linecap": "round" }));
      const [lastX, lastY] = coords[coords.length - 1];
      chart.append(svg("circle", { cx: lastX, cy: lastY, r: 7, fill: item.color, "fill-opacity": 0.22 }), svg("circle", { cx: lastX, cy: lastY, r: 3.5, fill: item.color, stroke: "var(--surface)", "stroke-width": 1.5 }));
    }
    const cross = svg("line", { y1: PAD.top, y2: height - PAD.bottom, class: "stats-crosshair", visibility: "hidden" });
    const dots = series.map(item => svg("circle", { r: 4, fill: item.color, stroke: "var(--surface)", "stroke-width": 2, visibility: "hidden" }));
    chart.append(cross, ...dots);
    wrap.append(chart);
    const tip = tooltipLayer(wrap);
    const pick = event => {
      const box = chart.getBoundingClientRect();
      const px = ((event.clientX - box.left) / box.width) * width;
      const index = Math.min(points.length - 1, Math.max(0, Math.round(((px - PAD.left) / plotWidth) * (points.length - 1))));
      const point = points[index];
      cross.setAttribute("x1", x(index));
      cross.setAttribute("x2", x(index));
      cross.setAttribute("visibility", "visible");
      series.forEach((item, seriesIndex) => {
        dots[seriesIndex].setAttribute("cx", x(index));
        dots[seriesIndex].setAttribute("cy", y(item.value(point)));
        dots[seriesIndex].setAttribute("visibility", "visible");
      });
      tip.show((x(index) / width) * box.width, (Math.min(...series.map(item => y(item.value(point)))) / height) * box.height,
        [bucketLabel(point.t, bucket, true), ...series.map(item => `${item.label}: ${format(item.value(point))}`)]);
    };
    chart.addEventListener("pointermove", pick);
    chart.addEventListener("pointerdown", pick);
    const clear = () => {
      cross.setAttribute("visibility", "hidden");
      for (const dot of dots) dot.setAttribute("visibility", "hidden");
      tip.hide();
    };
    // A finger lifted off the chart leaves the reading; tapping elsewhere clears it.
    chart.addEventListener("pointerleave", event => { if (event.pointerType === "mouse") clear(); });
    chart.addEventListener("pointerdown", () => pinTooltip(wrap, clear));
    chart.setAttribute("aria-label", `Wykres: ${series.map(item => item.label).join(" · ")}`);
    wrap.append(dataTable(chart.getAttribute("aria-label"), ["Okres", ...series.map(item => item.label)],
      points.map(point => [bucketLabel(point.t, bucket, true), ...series.map(item => format(item.value(point)))])));
    return wrap;
  }

  // Vertical bars, one series.
  function barChart(labels, values, tickEvery, describe) {
    const wrap = make("div", "stats-chart");
    const width = Math.max(260, root.clientWidth - 34);
    const height = 150;
    const chart = svg("svg", { viewBox: `0 0 ${width} ${height}`, width: "100%", height, role: "img" });
    const maxValue = niceMax(Math.max(1, ...values));
    const plotWidth = width - PAD.left - PAD.right;
    const plotHeight = height - PAD.top - PAD.bottom;
    const slot = plotWidth / values.length;
    const barWidth = Math.max(3, Math.min(28, slot - 2));
    const axisLabels = [];
    labels.forEach((label, index) => {
      if (index % tickEvery === 0) axisLabels.push({ x: PAD.left + slot * index + slot / 2, text: label });
    });
    axes(chart, width, height, maxValue, axisLabels);
    const tip = tooltipLayer(wrap);
    const barFill = gradient(chart, COLORS.series, 1, [[0, 1], [1, 0.35]]);
    values.forEach((value, index) => {
      const barHeight = (value / maxValue) * plotHeight;
      const bx = PAD.left + slot * index + (slot - barWidth) / 2;
      const by = PAD.top + plotHeight - barHeight;
      if (value > 0) {
        const radius = Math.min(6, barWidth / 2, barHeight);
        chart.append(svg("path", {
          d: `M${bx},${by + barHeight}V${by + radius}Q${bx},${by} ${bx + radius},${by}H${bx + barWidth - radius}Q${bx + barWidth},${by} ${bx + barWidth},${by + radius}V${by + barHeight}Z`,
          fill: barFill,
        }));
      }
      const hit = svg("rect", { x: PAD.left + slot * index, y: PAD.top, width: slot, height: plotHeight, fill: "transparent" });
      const show = () => {
        const box = chart.getBoundingClientRect();
        tip.show(((bx + barWidth / 2) / width) * box.width, (by / height) * box.height, describe(index, value));
      };
      hit.addEventListener("pointerenter", show);
      hit.addEventListener("pointerdown", show);
      hit.addEventListener("pointerleave", event => { if (event.pointerType === "mouse") tip.hide(); });
      hit.addEventListener("pointerdown", () => pinTooltip(wrap, () => tip.hide()));
      chart.append(hit);
    });
    wrap.append(chart);
    return wrap;
  }

  // heatmap shades a 7 × 24 grid of plays (rows Monday first) in five
  // GitHub-style steps of the busiest slot.
  function heatmap(grid) {
    const wrap = make("div", "stats-chart");
    const width = Math.max(260, root.clientWidth - 34);
    const left = 34, bottom = 20, gap = 2;
    const cell = Math.min(26, (width - left - 23 * gap) / 24);
    const gridWidth = left + 24 * cell + 23 * gap;
    const height = 7 * cell + 6 * gap + bottom;
    const max = Math.max(0, ...grid.flat());
    const dayName = index => new Date(2024, 0, 1 + index).toLocaleDateString((globalThis.I18N_LOCALE || "pl-PL"), { weekday: "long" });
    const chart = svg("svg", { viewBox: `0 0 ${gridWidth} ${height}`, width: gridWidth, height, role: "img", class: "stats-heatmap" });
    let busiest = [0, 0];
    grid.forEach((row, day) => row.forEach((value, hour) => { if (value > grid[busiest[0]][busiest[1]]) busiest = [day, hour]; }));
    chart.setAttribute("aria-label", max
      ? `Odtworzenia według dnia i godziny. Najwięcej: ${dayName(busiest[0])} ${hourLabel(busiest[1])}, ${plural(max, "play")}`
      : "Odtworzenia według dnia i godziny: brak");
    const tip = tooltipLayer(wrap);
    const level = value => (value && max ? Math.ceil((value / max) * 4) : 0);
    const fill = (rect, step) => {
      if (step) {
        rect.setAttribute("fill", COLORS.series);
        rect.setAttribute("fill-opacity", String(step / 4));
      } else rect.setAttribute("class", "stats-heat-empty");
    };
    WEEKDAYS.forEach((label, day) => {
      const y = day * (cell + gap);
      const text = svg("text", { x: 0, y: y + cell / 2 + 4, class: "stats-axis" });
      text.textContent = label;
      chart.append(text);
      grid[day].forEach((value, hour) => {
        const x = left + hour * (cell + gap);
        const rect = svg("rect", { x, y, width: cell, height: cell, rx: Math.min(3, cell / 4) });
        fill(rect, level(value));
        const show = () => {
          const box = chart.getBoundingClientRect();
          tip.show(((x + cell / 2) / gridWidth) * box.width, (y / height) * box.height, [`${dayName(day)} ${hourLabel(hour)}`, plural(value, "play")]);
        };
        rect.addEventListener("pointerenter", show);
        rect.addEventListener("pointerdown", show);
        rect.addEventListener("pointerleave", event => { if (event.pointerType === "mouse") tip.hide(); });
        rect.addEventListener("pointerdown", () => pinTooltip(wrap, () => tip.hide()));
        chart.append(rect);
      });
    });
    for (let hour = 0; hour < 24; hour += 6) {
      const text = svg("text", { x: left + hour * (cell + gap), y: height - 4, class: "stats-axis" });
      text.textContent = hourLabel(hour);
      chart.append(text);
    }
    const legend = make("div", "stats-heat-legend");
    legend.style.maxWidth = `${gridWidth}px`; // ends under the grid, which stops short of wide cards
    legend.append(make("span", "", "Mniej"));
    for (let step = 0; step <= 4; step++) {
      const swatch = make("span", step ? "stats-heat-swatch" : "stats-heat-swatch empty");
      if (step) {
        swatch.style.background = COLORS.series;
        swatch.style.opacity = String(step / 4);
      }
      legend.append(swatch);
    }
    legend.append(make("span", "", "Więcej"));
    wrap.append(chart, legend);
    return wrap;
  }

  function statTiles(totals, includeUsers) {
    const grid = make("div", "stats-tiles");
    const tiles = [["Odtworzenia", totals.plays.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), "plays"], ["Pełne obejrzenia", totals.viewings.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), "viewings"], ["Czas oglądania", duration(totals.watch_seconds), "time"]];
    if (includeUsers) tiles.push(["Użytkownicy", totals.users.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), "users"]);
    tiles.push(["Tytuły", totals.titles.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), "titles"]);
    if (!includeUsers) tiles.push(["Urządzenia", totals.devices.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), "devices"]);
    for (const [label, value, kind] of tiles) {
      const tile = make("div", `stats-tile stats-tile-${kind}`);
      tile.append(make("strong", "stats-tile-value", value), make("span", "stats-tile-label", label));
      grid.append(tile);
    }
    return grid;
  }

  function methodCard(methods) {
    const node = card("Jakość strumieni");
    const keys = ["direct_play", "direct_stream", "transcode"];
    const total = keys.reduce((sum, key) => sum + (methods[key] || 0), 0);
    if (total === 0) {
      node.append(make("p", "stats-empty", "Brak odtworzeń w tym okresie"));
      return node;
    }
    const bar = make("div", "stats-segments");
    bar.setAttribute("role", "img");
    bar.setAttribute("aria-label", keys.map(key => `${METHOD_LABELS[key]} ${methods[key] || 0}`).join(", "));
    const legend = make("div", "stats-legend stats-legend-figures");
    for (const key of keys) {
      const count = methods[key] || 0;
      const percent = Math.round((count / total) * 100);
      if (count > 0) {
        const segment = make("span", "stats-segment");
        segment.style.flexGrow = String(count);
        segment.style.background = COLORS[key];
        segment.title = `${METHOD_LABELS[key]}: ${count} (${percent}%)`;
        bar.append(segment);
      }
      const item = make("div", "stats-legend-item");
      const swatch = make("span", "stats-swatch");
      swatch.style.background = COLORS[key];
      const label = make("span", "stats-legend-label");
      label.append(swatch, make("span", "stats-legend-text", METHOD_LABELS[key]));
      item.append(label, make("strong", "stats-legend-value", `${percent}%`), make("span", "stats-legend-count", plural(count, "play")));
      legend.append(item);
    }
    node.append(bar, legend);
    return node;
  }

  function rankedBars(title, items, unit) {
    const node = card(title);
    if (!items?.length) {
      node.append(make("p", "stats-empty", "Brak odtworzeń w tym okresie"));
      return node;
    }
    const top = Math.max(...items.map(item => item.plays));
    const list = make("ol", "stats-meters");
    for (const item of items) {
      const row = make("li", "stats-meter");
      const track = make("span", "stats-meter-track");
      const fill = make("span", "stats-meter-fill");
      fill.style.width = `${(item.plays / top) * 100}%`;
      track.append(fill);
      const name = make("span", "stats-meter-name", item.name);
      name.title = item.name;
      row.append(name, track, make("span", "stats-meter-value", plural(item.plays, unit)));
      list.append(row);
    }
    node.append(list);
    return node;
  }

  // Bandwidth in kbps as Mbps, one decimal under 10.
  function mbps(kbps) {
    const value = kbps / 1000;
    return `${value < 10 ? value.toFixed(1) : Math.round(value)} Mbps`;
  }

  // Stream quality (quality.go): why streams transcode, direct play by
  // device, resolution changes and, server-wide only, bandwidth.
  function qualityCards(quality, includeBandwidth) {
    if (!quality) return [];
    const cards = [];
    const transcodes = (quality.hardware_transcodes || 0) + (quality.software_transcodes || 0);
    const reasons = rankedBars("Dlaczego strumienie są transkodowane", quality.reasons, "stream");
    if (!quality.reasons?.length) {
      reasons.querySelector(".stats-empty").textContent = transcodes ? "Brak zapisanych powodów tych transkodowań" : "Brak transkodowań w tym okresie";
    }
    if (transcodes) {
      const hardware = Math.round((quality.hardware_transcodes / transcodes) * 100);
      reasons.append(make("p", "stats-muted stats-peak", `${plural(transcodes, "transcode")} · ${hardware}% sprzętowo, ${100 - hardware}% programowo`));
    }
    cards.push(reasons);

    const devices = card("Odtwarzanie bezpośrednie według urządzeń");
    if (quality.devices?.length) {
      const list = make("ol", "stats-meters");
      for (const device of quality.devices) {
        const direct = device.direct_play + device.direct_stream;
        const percent = device.plays ? Math.round((direct / device.plays) * 100) : 0;
        const row = make("li", "stats-meter");
        row.title = `${device.name}: bezpośrednio ${device.direct_play}, strumień bezpośredni ${device.direct_stream}, transkodowanie ${device.transcode}`;
        const track = make("span", "stats-meter-track");
        const fill = make("span", "stats-meter-fill");
        fill.style.width = `${percent}%`;
        fill.style.background = COLORS.direct_play;
        track.append(fill);
        row.append(make("span", "stats-meter-name", device.name), track, make("span", "stats-meter-value", `${percent}% z ${plural(device.plays, "stream")}`));
        list.append(row);
      }
      devices.append(list);
    } else {
      devices.append(make("p", "stats-empty", "Brak odtworzeń w tym okresie"));
    }
    const resolutions = rankedBars("Zmiany rozdzielczości", quality.resolution_changes, "stream");
    if (!quality.resolution_changes?.length) resolutions.querySelector(".stats-empty").textContent = "Brak zmian rozdzielczości w tym okresie";
    cards.push(devices, resolutions);

    if (includeBandwidth && quality.bandwidth?.length) {
      const bandwidth = card("Przepustowość (Mb/s)");
      const legend = make("div", "stats-legend");
      const series = [["Najbardziej obciążona minuta", COLORS.series, point => point.peak_kbps / 1000], ["Lokalnie (średnio)", COLORS.direct_play, point => point.lan_kbps / 1000], ["Zdalnie (średnio)", COLORS.transcode, point => point.wan_kbps / 1000]];
      for (const [label, color] of series) {
        const item = make("span", "stats-legend-label");
        const swatch = make("span", "stats-swatch");
        swatch.style.background = color;
        item.append(swatch, document.createTextNode(label));
        legend.append(item);
      }
      bandwidth.append(legend, lineChart(series.map(([label, color, value]) => ({ label, color, value })), quality.bandwidth, state.data?.bucket || "day", value => mbps(value * 1000)));
      const peak = quality.peak_bandwidth;
      if (peak) bandwidth.append(make("p", "stats-muted stats-peak", `Szczyt ${mbps(peak.kbps)}, ${new Date(peak.at).toLocaleString((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short", hour: "numeric", minute: "2-digit" })}`));
      cards.push(bandwidth);
    }
    return cards;
  }

  function poster(url, className = "stats-poster") {
    const box = make("span", className);
    box.append(make("span", "ui-icon icon-playing stats-poster-fallback"));
    if (url) {
      const image = document.createElement("img");
      image.alt = "";
      image.loading = "lazy";
      image.referrerPolicy = "no-referrer";
      image.src = url;
      image.addEventListener("error", () => image.remove(), { once: true });
      box.append(image);
    }
    return box;
  }

  // Top users whose profile breakdown is open; kept across re-renders.
  const expandedPeople = new Set();

  function topList(title, items, valueKey, valueLabel, onSelect, showPoster = true, breakdown = null) {
    const node = card(title, "stats-top");
    if (!items?.length) {
      node.append(make("p", "stats-empty", "Jeszcze nic"));
      return node;
    }
    const heading = node.querySelector(".stats-card-title");
    heading.append(make("span", "stats-top-unit", valueLabel));
    const body = make("div", "stats-top-body");
    if (showPoster) body.append(poster(items[0].poster_url));
    const list = make("ol", "stats-top-list");
    items.forEach((item, index) => {
      const row = make("li", index === 0 ? "stats-top-row first" : "stats-top-row");
      const name = make(onSelect ? "button" : "span", "stats-top-name", item.title || item.name);
      if (onSelect) {
        name.type = "button";
        name.addEventListener("click", () => onSelect(item));
      }
      row.append(make("span", "stats-top-rank", String(index + 1)), name, make("span", "stats-top-value", String(item[valueKey])));
      list.append(row);
      const parts = breakdown?.(item) || [];
      if (!parts.length) return;
      row.classList.add("expandable");
      const key = String(item.person_id ?? item.key ?? item.name);
      const toggle = make("button", "stats-expand", "");
      toggle.type = "button";
      toggle.append(make("span", "ui-icon icon-chevron", ""));
      const sub = make("li", "stats-top-profiles");
      for (const part of parts) {
        const line = make("div", "stats-top-profile");
        line.append(make("span", "stats-top-profile-name", part.name), make("span", "stats-top-profile-value", String(part[valueKey])));
        sub.append(line);
      }
      const apply = () => {
        const open = expandedPeople.has(key);
        sub.hidden = !open;
        toggle.setAttribute("aria-expanded", String(open));
        toggle.setAttribute("aria-label", `${open ? "Zwiń" : "Rozwiń"} profile: ${item.title || item.name}`);
      };
      toggle.addEventListener("click", () => {
        if (expandedPeople.has(key)) expandedPeople.delete(key);
        else expandedPeople.add(key);
        apply();
      });
      apply();
      row.append(toggle);
      list.append(sub);
    });
    body.append(list);
    node.append(body);
    return node;
  }

  // titleName is a title that opens its page, or plain text without a key.
  function titleName(text, key, tag = "span") {
    if (!key) return make(tag, "", text);
    const button = make("button", "stats-link", text);
    button.type = "button";
    button.addEventListener("click", () => openTitle(key));
    if (tag === "strong") button.classList.add("strong");
    return button;
  }

  function recentList(title, plays, showPerson) {
    const node = card(title);
    if (!plays?.length) {
      node.append(make("p", "stats-empty", "Brak odtworzeń w tym okresie"));
      return node;
    }
    const list = make("ul", "stats-recent");
    for (const play of plays) {
      const row = make("li", "stats-recent-row");
      const copy = make("span", "stats-recent-copy");
      copy.append(titleName(play.title, play.title_key, "strong"));
      if (play.subtitle) copy.append(make("span", "", play.subtitle));
      const when = new Date(play.started_at).toLocaleString((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short", hour: "numeric", minute: "2-digit" });
      const who = showPerson ? withProfile(play.person, play.profile) : (showPerson === null && play.profile ? `profil ${play.profile}` : "");
      // The line wraps before the date rather than cutting the time off.
      const line = make("span", "stats-muted stats-wrap", [who, play.platform].filter(Boolean).map(part => `${part} · `).join(""));
      line.append(make("span", "stats-when", when));
      copy.append(line);
      const meta = make("span", "stats-recent-meta");
      const progress = play.active ? "is-active" : play.watched ? "is-watched" : "is-partial";
      meta.append(make("span", `stats-chip ${progress}`, play.active ? "Ogląda" : play.watched ? "Obejrzane" : play.percent_complete != null ? `${Math.round(play.percent_complete)}%` : duration(play.watch_seconds)));
      if (play.plays > 1) meta.append(make("span", "stats-method is-plain", plural(play.plays, "play")));
      if (play.method) meta.append(make("span", `stats-method method-${play.method}`, METHOD_LABELS[play.method] || play.method));
      row.append(poster(play.poster_url, "stats-poster small"), copy, meta);
      list.append(row);
    }
    node.append(list);
    return node;
  }

  // withProfile names the Silo profile beside the account, as Aktywność does.
  function withProfile(person, profile) {
    return profile && profile.toLowerCase() !== (person || "").toLowerCase() ? `${person} (${profile})` : person;
  }

  // namedProfiles is a breakdown worth showing: several profiles, or one
  // named differently from the person.
  function namedProfiles(name, profiles) {
    const list = profiles || [];
    return list.length > 1 || (list[0] && list[0].name.toLowerCase() !== (name || "").toLowerCase()) ? list : [];
  }

  function overTimeCards(data, includeConcurrency) {
    const cards = [];
    const points = data.plays_over_time || [];
    if (points.length) {
      const plays = card("Odtworzenia w czasie");
      plays.append(lineChart([{ label: "Odtworzenia", color: COLORS.series, value: point => point.plays }], points, data.bucket, value => String(value)));
      cards.push(plays);
      const watch = card("Czas oglądania");
      watch.append(lineChart([{ label: "Czas oglądania", color: COLORS.series, value: point => point.watch_seconds / 3600 }], points, data.bucket, value => duration(value * 3600), "h"));
      cards.push(watch);
    }
    if (includeConcurrency && data.concurrent?.length) {
      const concurrent = card("Równoczesne strumienie");
      const legend = make("div", "stats-legend");
      for (const [label, color] of [["Strumienie", COLORS.series], ["Transkodowania", COLORS.transcode]]) {
        const item = make("span", "stats-legend-label");
        const swatch = make("span", "stats-swatch");
        swatch.style.background = color;
        item.append(swatch, document.createTextNode(label));
        legend.append(item);
      }
      const peak = data.peak?.streams ? make("p", "stats-muted stats-peak", `Szczyt: ${data.peak.streams} strumieni${data.peak.at ? `, ${new Date(data.peak.at).toLocaleString((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short", hour: "numeric", minute: "2-digit" })}` : ""} · szczyt transkodowań: ${data.peak.transcodes}`) : null;
      concurrent.append(legend, lineChart([
        { label: "Strumienie", color: COLORS.series, value: point => point.streams },
        { label: "Transkodowania", color: COLORS.transcode, value: point => point.transcodes },
      ], data.concurrent, data.bucket, value => String(value)));
      if (peak) concurrent.append(peak);
      cards.push(concurrent);
    }
    const weekday = card("Odtworzenia według dnia");
    weekday.append(barChart(WEEKDAYS, data.by_weekday, 1, (index, value) => [WEEKDAYS[index], plural(value, "play")]));
    const hours = card("Godziny szczytu");
    hours.append(barChart([...Array(24).keys()].map(hourLabel), data.by_hour, 6, (index, value) => [hourLabel(index), plural(value, "play")]));
    cards.push(weekday, hours);
    if (data.by_weekday_hour?.some(row => row.some(Boolean))) {
      const active = card("Kiedy użytkownicy są aktywni");
      active.append(heatmap(data.by_weekday_hour));
      cards.push(active);
    }
    cards.push(methodCard(data.methods || {}));
    return cards;
  }

  function filters() {
    const bar = make("div", "stats-filters");
    const group = (name, options, current, onChange) => {
      const select = make("select", "range-select stats-select", "");
      select.setAttribute("aria-label", name);
      for (const [value, label] of options) {
        const option = document.createElement("option");
        option.value = value;
        option.textContent = label;
        select.append(option);
      }
      select.value = current;
      select.addEventListener("change", () => onChange(select.value));
      return select;
    };
    if (!state.title) {
      // Everyone, or one person (their accounts merged) from Ludzie.
      const people = [...(state.people || [])].sort((a, b) => a.display_name.localeCompare(b.display_name, "pl"));
      if (!people.length) void loadPeopleList();
      const options = [["", "Wszyscy użytkownicy"], ...people.map(person => [String(person.id), person.display_name])];
      if (state.person && !people.some(person => person.id === state.person)) options.push([String(state.person), state.data?.person?.display_name || "Wybrany użytkownik"]);
      bar.append(group("Użytkownik", options, state.person ? String(state.person) : "", value => {
        if (!value) { stopRenaming(); state.person = null; state.profile = ""; state.view = "overview"; load(); }
        else openPerson(Number(value));
      }));
    }
    const profiles = state.person ? state.data?.person?.profiles || [] : [];
    if (profiles.length > 1 || (state.profile && profiles.length)) {
      const options = [["", "Wszystkie profile"], ...profiles.map(name => [name, `Profil: ${name}`])];
      if (state.profile && !profiles.includes(state.profile)) options.push([state.profile, `Profil: ${state.profile}`]);
      bar.append(group("Profil", options, state.profile, value => { state.profile = value; load(); }));
    }
    if (!state.person && !state.title) {
      bar.append(group("Widok", [["overview", "Przegląd"], ["users", "Użytkownicy"], ["libraries", "Biblioteki"]], state.view, value => { state.view = value; load(); }));
    }
    bar.append(
      group("Okres", RANGES, state.range, value => { state.range = value; load(); }),
    );
    return bar;
  }

  let peopleListPending = false;
  async function loadPeopleList() {
    if (peopleListPending) return;
    peopleListPending = true;
    try {
      const response = await fetch("/api/people", { cache: "no-store", signal: AbortSignal.timeout(20000) });
      const people = response.ok ? await response.json() : [];
      if (Array.isArray(people) && people.length) {
        state.people = people;
        render();
      }
    } catch {
      // The picker just keeps "Wszyscy użytkownicy" until the next render.
    } finally {
      peopleListPending = false;
    }
  }

  function openPerson(id, profile = "") {
    stopRenaming();
    state.title = null;
    state.person = id;
    state.profile = profile;
    state.notice = "";
    load();
    document.querySelector(".page-shell")?.scrollTo(0, 0);
  }

  // openTitle shows a movie's or show's page; its back button returns to the
  // overview or person page it was opened from. History opens it for all time.
  function openTitle(key, range) {
    stopRenaming();
    if (range) state.range = range;
    if (!state.title) state.titleFrom = { person: state.person, view: state.view };
    state.title = key;
    state.titleData = null;
    load();
    document.querySelector(".page-shell")?.scrollTo(0, 0);
  }

  const openTitleItem = item => openTitle(item.key);

  function closeTitle() {
    const from = state.titleFrom || { person: null, view: "overview" };
    state.title = null;
    state.titleData = null;
    state.person = from.person;
    state.view = from.view;
    load();
  }

  function titleHeader(data) {
    const header = make("div", "stats-person-header stats-title-header");
    const back = make("button", "icon-button", "");
    back.type = "button";
    back.setAttribute("aria-label", "Wstecz");
    back.title = "Wstecz";
    back.append(make("span", "ui-icon icon-back"));
    back.addEventListener("click", closeTitle);
    const copy = make("div", "stats-title-copy");
    if (!data) {
      header.append(back);
      return header;
    }
    copy.append(make("h3", "stats-person-name", data.title), make("span", "stats-muted", data.kind === "show" ? "Serial" : "Film"));
    header.append(back, poster(data.poster_url, "stats-poster small"), copy);
    return header;
  }

  function viewerSummary(viewer, kind) {
    if (kind === "show") {
      const parts = [viewer.completed ? plural(viewer.completed, "episode") + " watched" : "Żaden odcinek nie został dokończony"];
      if (viewer.last_episode) parts.push(`ostatni ${viewer.last_episode}`);
      return parts.join(" · ");
    }
    if (viewer.completed > 1) return `Obejrzano ${viewer.completed} razy`;
    if (viewer.completed === 1) return "Obejrzane";
    return viewer.progress != null ? `Zatrzymano na ${Math.round(viewer.progress)}%` : `obejrzano ${duration(viewer.watch_seconds)}`;
  }

  function renderTitle(data) {
    const tiles = make("div", "stats-tiles");
    for (const [label, value, kind] of [["Odtworzenia", data.totals.plays.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), "plays"], ["Pełne obejrzenia", data.totals.viewings.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), "viewings"], ["Czas oglądania", duration(data.totals.watch_seconds), "time"], ["Widzowie", data.totals.viewers.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), "users"], ["Powtórki", data.totals.rewatches.toLocaleString((globalThis.I18N_LOCALE || "pl-PL")), "rewatches"]]) {
      const tile = make("div", `stats-tile stats-tile-${kind}`);
      tile.append(make("strong", "stats-tile-value", value), make("span", "stats-tile-label", label));
      tiles.append(tile);
    }
    const viewers = card("Kto oglądał");
    if (data.viewers?.length) {
      const list = make("ul", "stats-accounts");
      for (const viewer of data.viewers) {
        const row = make("li", "stats-account");
        const copy = make("span", "stats-recent-copy");
        const name = make("button", "stats-link strong", viewer.name);
        name.type = "button";
        name.addEventListener("click", () => openPerson(viewer.person_id));
        // A movie's summary already says "Obejrzano 2 razy".
        const rewatches = data.kind === "show" && viewer.rewatches ? ` · ${plural(viewer.rewatches, "rewatch")}` : "";
        copy.append(name, make("span", "stats-muted stats-wrap", `${viewerSummary(viewer, data.kind)}${rewatches} · ${plural(viewer.plays, "play")}`));
        row.append(copy, make("span", "stats-muted", relative(viewer.last_watched)));
        list.append(row);
      }
      viewers.append(list);
    } else viewers.append(make("p", "stats-empty", "Brak znanych widzów w tym okresie"));
    const content = [tiles, viewers];
    if (data.plays_over_time?.length) {
      const plays = card("Odtworzenia w czasie");
      plays.append(lineChart([{ label: "Odtworzenia", color: COLORS.series, value: point => point.plays }], data.plays_over_time, data.bucket, value => String(value)));
      content.push(plays);
    }
    if (data.kind === "show") content.push(rankedBars("Najczęściej oglądane odcinki", (data.episodes || []).map(episode => ({ name: episode.label, plays: episode.viewings })), "viewing"));
    content.push(methodCard(data.methods || {}), recentList("Odtworzenia", data.recent, true));
    return content;
  }

  function renderOverview(data) {
    const content = [statTiles(data.totals, true), ...overTimeCards(data, true), ...qualityCards(data.quality, true)];
    content.push(
      rankedBars("Najpopularniejsze platformy", data.platforms, "play"),
      topList("Najczęściej oglądane filmy", data.top_movies, "viewings", "Pełne obejrzenia", openTitleItem),
      topList("Najpopularniejsze filmy", data.popular_movies, "users", "Użytkownicy", openTitleItem),
      topList("Najczęściej oglądane seriale", data.top_shows, "viewings", "Pełne obejrzenia", openTitleItem),
      topList("Najpopularniejsze seriale", data.popular_shows, "users", "Użytkownicy", openTitleItem),
      topList("Najbardziej aktywni użytkownicy", (data.top_users || []).map(user => ({ ...user, title: user.name })), "viewings", "Pełne obejrzenia", user => openPerson(user.person_id), false,
        user => namedProfiles(user.name, user.profiles)),
      recentList("Ostatnio oglądane", data.recent, true),
    );
    return content;
  }

  function size(bytes) {
    return typeof formatBytes === "function" ? formatBytes(bytes) : `${(bytes / 1024 ** 3).toFixed(1)} GB`;
  }

  function recentlyAddedCard(titles) {
    const node = card("Ostatnio dodane");
    if (!titles?.length) {
      node.append(make("p", "stats-empty", "Jeszcze nic nie dodano"));
      return node;
    }
    const strip = make("ul", "stats-added-strip");
    for (const title of titles) {
      const item = make("li", "stats-added-item");
      const body = make(title.played ? "button" : "div", "stats-added-body");
      if (title.played) {
        body.type = "button";
        body.addEventListener("click", () => openTitle(title.key, "all"));
      }
      const when = new Date(title.added_at).toLocaleDateString((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short" });
      body.append(poster(title.poster_url, "stats-poster"), make("strong", "", title.title), make("span", "stats-muted", title.subtitle || when));
      if (title.subtitle) body.append(make("span", "stats-muted", when));
      item.append(body);
      strip.append(item);
    }
    node.append(strip);
    return node;
  }

  function libraryCard(library) {
    const node = card(library.name);
    const tv = library.episodes > 0 || library.type === "tv" || library.type === "series" || library.type === "shows";
    const figures = make("dl", "stats-figures");
    const rows = [
      [tv ? "Seriale" : "Filmy", library.titles.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"))],
      ...(tv ? [["Odcinki", library.episodes.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"))]] : []),
      ["Rozmiar", size(library.bytes)],
      ["Dodane", tv ? plural(library.added_episodes, "episode") : plural(library.added_titles, tv ? "show" : "movie")],
      ["Odtworzenia", library.plays.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"))],
      ["Pełne obejrzenia", library.viewings.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"))],
      ["Czas oglądania", duration(library.watch_seconds)],
      ["Widzowie", library.viewers.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"))],
      ["Nigdy nieodtworzone", library.titles ? `${library.never_played.toLocaleString((globalThis.I18N_LOCALE || "pl-PL"))} (${Math.round((library.never_played / library.titles) * 100)}%)` : "0"],
    ];
    for (const [label, value] of rows) {
      const figure = make("div", "stats-figure");
      figure.append(make("dt", "", label), make("dd", "", value));
      figures.append(figure);
    }
    node.append(figures);
    return node;
  }

  function renderLibraries(data) {
    const content = [];
    if (!data.libraries.length) {
      const empty = card("Biblioteki");
      empty.append(make("p", "stats-empty", data.error
        ? `Nie udało się odczytać katalogu Silo: ${data.error}`
        : "Statystyki bibliotek pochodzą z katalogu Silo, który Siloscope odczytuje co sześć godzin. Jeszcze nic nie odczytano."));
      return [empty];
    }
    content.push(recentlyAddedCard(data.recently_added));
    if (data.added_over_time?.length) {
      const added = card("Dodawane w czasie");
      added.append(lineChart([{ label: "Filmy i odcinki", color: COLORS.series, value: point => point.items.reduce((sum, count) => sum + count, 0) }],
        data.added_over_time, data.bucket, value => String(value)));
      content.push(added);
    }
    content.push(...data.libraries.map(libraryCard));
    const unplayed = card("Nigdy nieodtworzone, od największych");
    if (data.never_played?.length) {
      const list = make("ul", "stats-accounts");
      for (const title of data.never_played) {
        const row = make("li", "stats-account");
        const copy = make("span", "stats-recent-copy");
        const added = `dodano ${new Date(title.added_at).toLocaleDateString((globalThis.I18N_LOCALE || "pl-PL"), { day: "numeric", month: "short", year: "numeric" })}`;
        copy.append(make("strong", "", title.title), make("span", "stats-muted", [title.library, added].filter(Boolean).join(" · ")));
        row.append(copy, make("span", "stats-muted", size(title.bytes)));
        list.append(row);
      }
      unplayed.append(list);
    } else unplayed.append(make("p", "stats-empty", "Wszystko zostało odtworzone co najmniej raz"));
    content.push(unplayed);
    const updated = data.updated_at ? `Katalog odczytano: ${relative(Date.parse(data.updated_at))}.` : "";
    content.push(make("p", "stats-muted stats-footnote", `${updated} Liczą się odtworzenia tytułów z bibliotek Silo. „Nigdy nieodtworzone” obejmuje cały czas.`.trim()));
    return content;
  }

  function renderUsers(users) {
    const content = [];
    const controls = make("div", "stats-user-controls");
    const search = document.createElement("input");
    search.type = "search";
    search.className = "stats-search";
    search.placeholder = "Szukaj użytkowników";
    search.setAttribute("aria-label", "Szukaj użytkowników");
    search.value = state.query;
    const sortSelect = document.createElement("select");
    sortSelect.className = "stats-sort";
    sortSelect.setAttribute("aria-label", "Sortuj użytkowników");
    for (const [value, label] of [["viewings", "Najwięcej obejrzeń"], ["watch", "Najdłużej oglądający"], ["active", "Ostatnia aktywność"], ["name", "Nazwa"]]) {
      const option = make("option", "", label);
      option.value = value;
      option.selected = value === state.sort;
      sortSelect.append(option);
    }
    controls.append(search, sortSelect);
    content.push(controls);
    const list = make("ul", "stats-users");
    const draw = () => {
      const query = state.query.trim().toLowerCase();
      const sorted = users.filter(user => !query || user.name.toLowerCase().includes(query));
      const sorters = {
        viewings: (a, b) => b.viewings - a.viewings || b.plays - a.plays || a.name.localeCompare(b.name),
        watch: (a, b) => b.watch_seconds - a.watch_seconds || a.name.localeCompare(b.name),
        active: (a, b) => (b.last_active || 0) - (a.last_active || 0),
        name: (a, b) => a.name.localeCompare(b.name),
      };
      sorted.sort(sorters[state.sort]);
      list.replaceChildren();
      for (const user of sorted) {
        const row = make("li");
        const button = make("button", "stats-user");
        button.type = "button";
        button.addEventListener("click", () => openPerson(user.person_id));
        const avatar = make("span", "stats-avatar", (user.name || "?").trim().charAt(0).toUpperCase());
        const copy = make("span", "stats-user-copy");
        copy.append(make("strong", "", user.name));
        copy.append(make("span", "stats-muted", `${plural(user.devices, "device")} · ${plural(user.titles, "title")}`));
        const figures = make("span", "stats-user-figures");
        figures.append(make("strong", "", plural(user.viewings, "viewing")), make("span", "stats-muted", plural(user.plays, "play")), make("span", "stats-muted", duration(user.watch_seconds)), make("span", "stats-muted", relative(user.last_active)));
        button.append(avatar, copy, figures);
        row.append(button);
        const profiles = namedProfiles(user.name, user.profiles);
        if (profiles.length) {
          const sub = make("ul", "stats-user-profiles");
          sub.setAttribute("aria-label", `Profile: ${user.name}`);
          for (const profile of profiles) {
            const item = make("li");
            const open = make("button", "stats-user-profile");
            open.type = "button";
            open.addEventListener("click", () => openPerson(user.person_id, profile.name));
            open.append(make("span", "stats-user-profile-name", profile.name),
              make("span", "stats-muted", `${plural(profile.viewings, "viewing")} · ${plural(profile.plays, "play")} · ${duration(profile.watch_seconds)}`));
            item.append(open);
            sub.append(item);
          }
          row.append(sub);
        }
        list.append(row);
      }
      if (!sorted.length) list.append(make("li", "stats-empty", "Brak pasujących użytkowników"));
    };
    search.addEventListener("input", () => { state.query = search.value; draw(); });
    sortSelect.addEventListener("change", () => { state.sort = sortSelect.value; draw(); });
    draw();
    const count = make("p", "stats-muted stats-user-count", `${PL.count(users.length, ["użytkownik", "użytkownicy", "użytkowników"])}`);
    content.push(count, list);
    return content;
  }

  function personHeader(person) {
    const header = make("div", "stats-person-header");
    const back = make("button", "icon-button", "");
    back.type = "button";
    back.setAttribute("aria-label", "Wróć do użytkowników");
    back.title = "Wróć do użytkowników";
    back.append(make("span", "ui-icon icon-back"));
    back.addEventListener("click", () => { stopRenaming(); state.person = null; state.profile = ""; state.view = "users"; load(); });
    if (state.renaming) {
      header.classList.add("renaming");
      header.append(back, renameForm(person));
      return header;
    }
    const rename = make("button", "stats-text-button", "Zmień nazwę");
    rename.type = "button";
    rename.addEventListener("click", () => {
      state.renaming = true;
      state.renameDraft = person.name;
      state.renameError = "";
      render();
    });
    header.append(back, make("span", "stats-avatar large", (person.name || "?").charAt(0).toUpperCase()), make("h3", "stats-person-name", person.name), rename);
    return header;
  }

  function stopRenaming() {
    state.renameFocused = false;
    state.renaming = false;
    state.renameDraft = "";
    state.renameError = "";
    state.renameSaving = false;
  }

  // The name becomes an editable field on the page. Browser pop-ups such as
  // prompt() look out of place on phones and are blocked in embedded web views.
  function renameForm(person) {
    const form = make("form", "stats-rename-form");
    form.noValidate = true;
    const input = document.createElement("input");
    input.className = "stats-rename-input";
    input.value = state.renameDraft;
    input.maxLength = 100;
    input.autocomplete = "off";
    input.spellcheck = false;
    input.setAttribute("enterkeyhint", "done");
    input.setAttribute("aria-label", "Nazwa wyświetlana dla tej osoby");
    input.disabled = state.renameSaving;
    input.addEventListener("input", () => { state.renameDraft = input.value; });
    input.addEventListener("keydown", event => {
      if (event.key === "Escape") {
        event.preventDefault();
        stopRenaming();
        render();
      }
    });
    const actions = make("div", "stats-rename-actions");
    const cancel = make("button", "stats-text-button", "Anuluj");
    cancel.type = "button";
    cancel.disabled = state.renameSaving;
    cancel.addEventListener("click", () => { stopRenaming(); render(); });
    const save = make("button", "stats-filter active", state.renameSaving ? "Zapisywanie…" : "Zapisz");
    save.type = "submit";
    save.disabled = state.renameSaving;
    actions.append(cancel, save);
    form.append(input);
    if (state.renameError) {
      const error = make("p", "stats-rename-error", state.renameError);
      error.setAttribute("role", "alert");
      form.append(error);
    }
    form.append(actions);
    form.addEventListener("submit", async event => {
      event.preventDefault();
      const name = state.renameDraft.trim();
      if (!name || name.length > 100) {
        state.renameError = "Nazwa musi mieć od 1 do 100 znaków.";
        render();
        return;
      }
      if (name === person.name) {
        stopRenaming();
        render();
        return;
      }
      state.renameSaving = true;
      state.renameError = "";
      render();
      const saved = await changePeople({ action: "rename", person_id: person.id, display_name: name }, person.id);
      if (saved) stopRenaming();
      else {
        state.renameSaving = false;
        state.renameError = state.notice || "Nie udało się zapisać nazwy.";
        state.notice = "";
        render();
      }
    });
    // Focus once the form is on the page; keep the caret where it was on re-renders.
    requestAnimationFrame(() => {
      if (!input.isConnected || state.renameSaving) return;
      input.focus();
      if (!state.renameFocused) {
        input.select();
        state.renameFocused = true;
      }
    });
    return form;
  }

  // changePeople links, unlinks or renames, then shows the person who now
  // holds the account in question (linking can move to the other person).
  async function changePeople(body, followAccountOrPerson, followAccount = false) {
    state.notice = "";
    try {
      const response = await fetch("/api/people", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body), signal: AbortSignal.timeout(10000) });
      const payload = await response.json();
      if (!response.ok) throw new Error(payload?.error || "Nie udało się zapisać zmiany");
      state.people = payload;
      const target = followAccount
        ? payload.find(person => person.accounts.some(account => account.id === followAccountOrPerson))
        : payload.find(person => person.id === followAccountOrPerson);
      state.notice = { link: "Połączono konta", unlink: "Odłączono konto", rename: "Zapisano nazwę" }[body.action];
      if (target) state.person = target.id;
      load();
      return true;
    } catch (error) {
      state.notice = error.message || "Nie udało się zapisać zmiany";
      render();
      return false;
    }
  }

  function renderPerson(data) {
    const person = data.person;
    const accounts = card("Konta");
    const accountList = make("ul", "stats-accounts");
    for (const account of person.accounts) {
      const row = make("li", "stats-account");
      const copy = make("span", "stats-recent-copy");
      copy.append(make("strong", "", `${account.display_name || account.username || account.external_id}`));
      const details = [account.email, account.link_method === "manual" ? "Połączone ręcznie" : ""].filter(Boolean).join(" · ");
      if (details) copy.append(make("span", "stats-muted", details));
      const side = make("span", "stats-account-side");
      side.append(make("span", "stats-muted", `Ostatnio aktywny: ${relative(account.last_seen)}`));
      if (person.accounts.length > 1) {
        const unlink = make("button", "stats-text-button", "Odłącz");
        unlink.type = "button";
        unlink.setAttribute("aria-label", `Odłącz konto ${account.display_name || account.username || account.external_id}`);
        // The rest of this person stays on this page; the unlinked account becomes its own person.
        const remaining = person.accounts.find(other => other.id !== account.id);
        unlink.addEventListener("click", () => changePeople({ action: "unlink", account_id: account.id }, remaining.id, true));
        side.append(unlink);
      }
      row.append(copy, side);
      accountList.append(row);
    }
    accounts.append(accountList);
    // Linking only matters when one human can have accounts in several sources
    // (Silo and Plex); with a single source every account is its own person.
    const sources = new Set(state.people.concat(person).flatMap(other => other.accounts.map(account => account.source)));
    const candidates = sources.size < 2 ? [] : state.people
      .filter(other => other.id !== person.id)
      .flatMap(other => other.accounts.map(account => ({ person: other, account })))
      .sort((a, b) => a.person.display_name.localeCompare(b.person.display_name));
    if (candidates.length) {
      const form = make("div", "stats-link-form");
      const select = document.createElement("select");
      select.className = "stats-sort";
      select.setAttribute("aria-label", "Konto do połączenia z tą osobą");
      const placeholder = make("option", "", "Połącz inne konto…");
      placeholder.value = "";
      select.append(placeholder);
      for (const { person: other, account } of candidates) {
        const option = make("option", "", `${other.display_name} — ${account.username || account.display_name || account.external_id}${account.email ? ` · ${account.email}` : ""}`);
        option.value = String(account.id);
        select.append(option);
      }
      const link = make("button", "stats-filter", "Połącz");
      link.type = "button";
      link.disabled = true;
      select.addEventListener("change", () => { link.disabled = !select.value; });
      link.addEventListener("click", () => {
        const chosen = Number(select.value);
        if (chosen) changePeople({ action: "link", account_ids: [person.accounts[0].id, chosen] }, person.accounts[0].id, true);
      });
      form.append(select, link);
      accounts.append(form);
    }
    if (state.notice) accounts.append(make("p", "stats-muted stats-notice", state.notice));
    const devices = card("Urządzenia");
    if (data.devices?.length) {
      const list = make("ul", "stats-accounts");
      for (const device of data.devices) {
        const row = make("li", "stats-account");
        const copy = make("span", "stats-recent-copy");
        copy.append(make("strong", "", device.name), make("span", "stats-muted", [device.platform, plural(device.plays, "play")].filter(Boolean).join(" · ")));
        row.append(copy, make("span", "stats-muted", relative(device.last_seen)));
        list.append(row);
      }
      devices.append(list);
    } else devices.append(make("p", "stats-empty", "Brak urządzeń w tym okresie"));
    const addresses = card("Adresy IP");
    if (data.addresses?.length) {
      const list = make("ul", "stats-accounts");
      for (const address of data.addresses) {
        const row = make("li", "stats-account");
        const copy = make("span", "stats-recent-copy");
        copy.append(make("strong", "", address.ip), make("span", "stats-muted", [address.location ? address.location.toUpperCase() : "", plural(address.plays, "play")].filter(Boolean).join(" · ")));
        row.append(copy, make("span", "stats-muted", relative(address.last_seen)));
        list.append(row);
      }
      addresses.append(list);
    } else addresses.append(make("p", "stats-empty", "Brak adresów w tym okresie"));
    const breakdown = state.profile ? [] : namedProfiles(person.name, data.top_users?.[0]?.profiles);
    const profileCard = card("Profile");
    if (breakdown.length) {
      const list = make("ul", "stats-accounts");
      for (const profile of breakdown) {
        const row = make("li");
        const open = make("button", "stats-user-profile");
        open.type = "button";
        open.addEventListener("click", () => { state.profile = profile.name; load(); });
        open.append(make("span", "stats-user-profile-name", profile.name),
          make("span", "stats-muted", `${plural(profile.viewings, "viewing")} · ${plural(profile.plays, "play")} · ${duration(profile.watch_seconds)}`));
        row.append(open);
        list.append(row);
      }
      profileCard.append(list);
    }
    return [
      statTiles(data.totals, false),
      ...(breakdown.length ? [profileCard] : []),
      accounts,
      ...overTimeCards(data, false),
      ...qualityCards(data.quality, false),
      rankedBars("Platformy", data.platforms, "play"),
      topList("Najczęściej oglądane seriale", data.top_shows, "viewings", "Pełne obejrzenia", openTitleItem),
      topList("Najczęściej oglądane filmy", data.top_movies, "viewings", "Pełne obejrzenia", openTitleItem),
      devices,
      addresses,
      recentList("Ostatnie odtworzenia", data.recent, state.profile || (person.profiles || []).length < 2 ? false : null),
    ];
  }

  function render() {
    const content = [];
    if (state.title) content.push(titleHeader(state.titleData));
    else if (state.person && state.data?.person) content.push(personHeader(state.data.person));
    content.push(filters());
    if (state.error) content.push(make("p", "inline-message", state.error));
    else if (state.title) content.push(...(state.titleData ? renderTitle(state.titleData) : [make("p", "stats-muted", "Ładowanie…")]));
    else if (state.loading && !state.data && !state.users && !state.libraries) content.push(make("p", "stats-muted", "Ładowanie statystyk…"));
    else if (state.person && state.data?.person) content.push(...renderPerson(state.data));
    else if (state.view === "users" && state.users) content.push(...renderUsers(state.users));
    else if (state.view === "libraries" && state.libraries) content.push(...renderLibraries(state.libraries));
    else if (state.view === "overview" && state.data) content.push(...renderOverview(state.data));
    root.replaceChildren(...content);
    root.setAttribute("aria-busy", String(state.loading));
  }

  async function load() {
    const id = ++request;
    state.loading = true;
    state.error = "";
    render();
    const params = new URLSearchParams({ range: state.range, source: state.source, tz: zone });
    try {
      if (state.title) {
        params.set("key", state.title);
        const response = await fetch(`/api/stats/title?${params}`, { cache: "no-store", signal: AbortSignal.timeout(20000) });
        if (response.status === 404) {
          if (id !== request) return;
          state.titleData = null;
          state.error = "Brak odtworzeń tego tytułu w tym okresie.";
          state.loading = false;
          render();
          return;
        }
        if (!response.ok) throw new Error();
        const data = await response.json();
        if (id !== request) return;
        state.titleData = data;
      } else if (state.view === "libraries" && !state.person) {
        const response = await fetch(`/api/stats/libraries?${params}`, { cache: "no-store", signal: AbortSignal.timeout(20000) });
        if (!response.ok) throw new Error();
        const libraries = await response.json();
        if (id !== request) return;
        state.libraries = libraries;
      } else if (state.view === "users" && !state.person) {
        const response = await fetch(`/api/stats/users?${params}`, { cache: "no-store", signal: AbortSignal.timeout(20000) });
        if (!response.ok) throw new Error();
        const users = await response.json();
        if (id !== request) return;
        state.users = users;
      } else {
        if (state.person) params.set("person", state.person);
        if (state.person && state.profile) params.set("profile", state.profile);
        const [response, people] = await Promise.all([
          fetch(`/api/stats?${params}`, { cache: "no-store", signal: AbortSignal.timeout(20000) }),
          state.person ? fetch("/api/people", { cache: "no-store", signal: AbortSignal.timeout(20000) }).then(reply => reply.ok ? reply.json() : null) : Promise.resolve(null),
        ]);
        if (!response.ok) throw new Error();
        const data = await response.json();
        if (id !== request) return;
        state.data = data;
        // Only a fresh list replaces the people the picker already has.
        if (Array.isArray(people) && people.length) state.people = people;
      }
    } catch {
      if (id !== request) return;
      state.error = "Statystyki są niedostępne. Sprawdź, czy zapisywanie historii jest skonfigurowane.";
    }
    state.loading = false;
    render();
  }

  let loadedOnce = false;
  window.addEventListener("monitor-view-change", () => {
    if (root.closest("[data-view]")?.hidden) return;
    if (!loadedOnce) {
      loadedOnce = true;
      load();
    } else render();
  });
  window.addEventListener("monitor-theme-change", () => {
    readColors();
    if (loadedOnce && !root.closest("[data-view]")?.hidden) render();
  });
  let resizeFrame = 0;
  window.addEventListener("resize", () => {
    if (root.closest("[data-view]")?.hidden) return;
    window.cancelAnimationFrame(resizeFrame);
    resizeFrame = window.requestAnimationFrame(render);
  });
  return { load, openTitle };
})();
