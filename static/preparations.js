"use strict";

// Download preparations: the remuxes and transcodes Silo runs to turn a library
// file into an offline download. Jobs keeps the latest list here; the Nodes tab
// shows the jobs each transcode node runs and the Tasks tab shows them all.
// Silo does not report the output file's size, so the size after is an estimate
// from the bitrate cap and the running time.
const Preparations = (() => {
  let items = [];
  // Jobs being canceled, and jobs already canceled: a list read just before the
  // cancel may still hold those.
  const stopping = new Set(), stopped = new Set();

  const CODECS = {
    h264: "H.264", avc: "H.264", hevc: "HEVC", h265: "HEVC", av1: "AV1", vp9: "VP9", vp8: "VP8", mpeg2video: "MPEG-2", mpeg4: "MPEG-4", vc1: "VC-1",
    aac: "AAC", ac3: "AC-3", eac3: "E-AC-3", truehd: "TrueHD", dts: "DTS", "dts-hd": "DTS-HD", dtshd: "DTS-HD", flac: "FLAC", opus: "Opus", mp3: "MP3", pcm: "PCM", vorbis: "Vorbis", alac: "ALAC",
  };
  // Typical audio bitrates, used only for the size estimate.
  const AUDIO_KBPS = { aac: 192, opus: 160, mp3: 192, ac3: 640, eac3: 640, dts: 1536, "dts-hd": 3000, dtshd: 3000, truehd: 3000, flac: 1500, alac: 1500, pcm: 1536, vorbis: 192 };
  // done and canceled are Siloscope's own: the node task history marks a job
  // so once Silo stops listing it.
  const STATES = { running: "W toku", queued: "W kolejce", retrying: "Ponawianie", paused: "Wstrzymane", failed: "Błąd", done: "Gotowe", canceled: "Anulowane" };
  const STATE_KINDS = { running: "running", queued: "queued", retrying: "warning", paused: "queued", failed: "error", done: "online", canceled: "queued" };

  function codec(value) {
    const key = String(value || "").toLowerCase();
    if (!key) return "";
    if (key === "copy") return "bez zmian";
    return CODECS[key] || key.toUpperCase();
  }

  function channels(value) {
    const count = Number(value);
    return ({ 1: "1.0", 2: "2.0", 6: "5.1", 7: "6.1", 8: "7.1" })[count] || (count > 0 ? `${count} kan.` : "");
  }

  const decimal = new Intl.NumberFormat((globalThis.I18N_LOCALE || "pl-PL"), { maximumFractionDigits: 1 });

  function bytes(value) {
    const size = Number(value);
    if (!Number.isFinite(size) || size <= 0) return "";
    const units = ["B", "kB", "MB", "GB", "TB"];
    let unit = 0, scaled = size;
    while (scaled >= 1000 && unit < units.length - 1) { scaled /= 1000; unit += 1; }
    return `${decimal.format(scaled)} ${units[unit]}`;
  }

  function bitrate(kbps) {
    const value = Number(kbps);
    if (!Number.isFinite(value) || value <= 0) return "";
    return value >= 1000 ? `${decimal.format(value / 1000)} Mb/s` : `${Math.round(value)} kb/s`;
  }

  function span(seconds) {
    if (!Number.isFinite(seconds) || seconds < 0) return "";
    if (seconds < 60) return "<1 min";
    const minutes = Math.round(seconds / 60);
    if (minutes < 60) return `${minutes} min`;
    return `${Math.floor(minutes / 60)} h ${minutes % 60} min`;
  }

  function clock(seconds) {
    if (!Number.isFinite(seconds) || seconds < 0) return "--";
    const total = Math.round(seconds);
    const h = Math.floor(total / 3600), m = Math.floor((total % 3600) / 60), s = total % 60;
    return h ? `${h}:${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")}` : `${m}:${String(s).padStart(2, "0")}`;
  }

  function episodeLabel(job) {
    const season = Number(job.season_number), episode = Number(job.episode_number);
    if (job.season_number == null || job.episode_number == null || !Number.isFinite(season) || !Number.isFinite(episode)) return "";
    return `S${String(season).padStart(2, "0")}E${String(episode).padStart(2, "0")}`;
  }

  function title(job) {
    return job.series_name || job.media_title || `Plik ${job.media_file_id}`;
  }

  function subtitle(job) {
    if (!job.series_name) return "";
    return [episodeLabel(job), job.episode_name || (job.media_title !== job.series_name ? job.media_title : "")].filter(Boolean).join(" ");
  }

  function audioTracks(tracks) {
    if (!Array.isArray(tracks) || !tracks.length) return "";
    const groups = new Map();
    for (const track of tracks) {
      const label = [codec(track.codec), channels(track.channels)].filter(Boolean).join(" ") || "audio";
      groups.set(label, (groups.get(label) || 0) + 1);
    }
    return [...groups].map(([label, count]) => (count > 1 ? `${count}× ${label}` : label)).join(", ");
  }

  function sourceText(job) {
    const source = job.source || {};
    const video = [codec(source.video_codec), source.resolution, source.hdr ? "HDR" : ""].filter(Boolean).join(" ");
    return [String(source.container || "").toUpperCase(), video, audioTracks(source.audio_tracks), bitrate(source.bitrate_kbps)].filter(Boolean).join(" · ");
  }

  function outputText(job) {
    const output = job.output || {};
    const remux = job.format === "remux";
    const videoCopy = remux || String(output.video_codec).toLowerCase() === "copy";
    const video = videoCopy
      ? "obraz bez zmian"
      : [codec(output.video_codec), output.resolution, output.bitrate_kbps ? `≤ ${bitrate(output.bitrate_kbps)}` : ""].filter(Boolean).join(" ");
    const audioCopy = remux || String(output.audio_codec).toLowerCase() === "copy";
    const audio = audioCopy ? "dźwięk bez zmian" : `${codec(output.audio_codec)}${output.all_audio_tracks ? " (wszystkie ścieżki)" : ""}`;
    const toneMap = output.tone_map_mode ? `HDR → SDR (${output.tone_map_mode})` : "";
    return [String(output.container || "").toUpperCase(), video, audio, toneMap].filter(Boolean).join(" · ");
  }

  // The output's size, estimated: a remux or a video copy keeps about the
  // source size; a transcode writes at most its video cap plus the audio.
  function estimatedSize(job) {
    const source = job.source || {}, output = job.output || {};
    const sourceSize = Number(source.file_size) || 0;
    const duration = Number(source.duration_seconds) || Number(job.progress?.duration_seconds) || 0;
    if (job.format === "remux" || String(output.video_codec).toLowerCase() === "copy") {
      return sourceSize > 0 ? { bytes: sourceSize, approx: true } : null;
    }
    const videoKbps = Number(output.bitrate_kbps);
    if (!(videoKbps > 0) || !(duration > 0)) return null;
    const tracks = Array.isArray(source.audio_tracks) && source.audio_tracks.length ? source.audio_tracks : [{}];
    const kept = output.all_audio_tracks ? tracks : tracks.slice(0, 1);
    const audioCopy = String(output.audio_codec).toLowerCase() === "copy";
    const audioKbps = kept.reduce((total, track) => {
      const name = String(audioCopy ? track.codec : output.audio_codec).toLowerCase();
      return total + (AUDIO_KBPS[name] || 192);
    }, 0);
    let estimate = ((videoKbps + audioKbps) * 1000 / 8) * duration;
    const sourceKbps = Number(source.bitrate_kbps);
    // A cap above the source's own bitrate does not grow the file.
    if (sourceSize > 0 && (estimate > sourceSize || (sourceKbps > 0 && videoKbps >= sourceKbps))) estimate = sourceSize;
    return { bytes: estimate, cap: true };
  }

  function sizeText(job) {
    const sourceSize = Number(job.source?.file_size) || 0;
    const estimate = estimatedSize(job);
    const before = bytes(sourceSize) || "?";
    if (!estimate) return `${before} → nieznany`;
    if (job.format === "remux" || estimate.approx) return `${before} → ~${bytes(estimate.bytes)} (bez zmian)`;
    const change = sourceSize > 0 ? Math.round((estimate.bytes / sourceSize - 1) * 100) : null;
    const delta = change === null ? "" : change === 0 ? " (bez zmian)" : ` (${change > 0 ? "+" : "−"}${Math.abs(change)}%)`;
    return `${before} → maks. ~${bytes(estimate.bytes)}${delta}`;
  }

  function timing(job) {
    const progress = job.progress;
    const duration = Number(progress?.duration_seconds) || Number(job.source?.duration_seconds) || 0;
    const encoded = Number(progress?.encoded_seconds) || 0;
    const speed = Number(progress?.speed) || 0;
    const fraction = progress && duration > 0 ? Math.min(1, encoded / duration) : null;
    let remaining = null, total = null;
    if (fraction !== null && speed > 0) {
      remaining = (duration - encoded) / speed;
      total = duration / speed;
    } else if (fraction > 0.01 && job.started_at) {
      const elapsed = (Date.now() - Date.parse(job.started_at)) / 1000;
      if (elapsed > 0) { total = elapsed / fraction; remaining = total - elapsed; }
    }
    return { fraction, encoded, duration, speed, remaining, total };
  }

  function stateBadge(job) {
    const { fraction } = timing(job);
    let label = STATES[job.state] || job.state || "";
    if (job.state === "running" && fraction !== null) label = `${Math.floor(fraction * 100)}%`;
    if (job.state === "queued" && Number.isFinite(job.queue_position)) label = `W kolejce #${job.queue_position}`;
    return { kind: STATE_KINDS[job.state] || "queued", label };
  }

  // [label, value] rows describing a job.
  function details(job) {
    const time = timing(job);
    const rows = [];
    rows.push(["Rodzaj", job.format === "remux" ? "Remux (bez transkodowania)" : "Transkodowanie"]);
    rows.push(["Źródło", sourceText(job) || "brak danych"]);
    rows.push(["Cel", outputText(job) || "brak danych"]);
    rows.push(["Rozmiar", sizeText(job)]);
    if (job.state === "running") {
      if (job.progress) {
        const parts = [`${clock(time.encoded)} / ${clock(time.duration)}`];
        if (time.speed > 0) parts.push(`${decimal.format(time.speed)}× czasu rzeczywistego`);
        rows.push(["Postęp", parts.join(" · ")]);
      } else rows.push(["Postęp", job.progress_unavailable ? "węzeł nie raportuje postępu" : "czekam na pierwszy odczyt"]);
      const eta = [];
      if (time.remaining !== null) eta.push(`zostało ~${span(time.remaining)}`);
      if (time.total !== null) eta.push(`całość ~${span(time.total)}`);
      if (eta.length) rows.push(["Czas", eta.join(" · ")]);
    }
    const requester = job.requesters?.[0];
    if (requester) {
      const device = [requester.device_name, requester.device_platform].filter(Boolean).join(", ");
      const more = job.requesters.length > 1 ? ` +${job.requesters.length - 1}` : "";
      rows.push(["Dla", `${requester.profile_name || requester.username}${device ? ` (${device})` : ""}${more}`]);
    }
    if (job.worker?.name) rows.push(["Wykonuje", job.worker.kind === "node" ? `węzeł ${job.worker.name}` : `serwer ${job.worker.name}`]);
    if (job.attempts > 1 || job.state === "retrying") rows.push(["Próba", `${job.attempts}/${job.max_attempts}`]);
    if (job.error && (job.state === "retrying" || job.state === "failed")) rows.push(["Błąd", job.error]);
    return rows;
  }

  function element(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text) node.textContent = text;
    return node;
  }

  function detailList(job, skip = []) {
    const list = element("dl", "prep-details");
    for (const [label, value] of details(job)) {
      if (skip.includes(label)) continue;
      list.append(element("dt", "", label), element("dd", "", value));
    }
    return list;
  }

  function progressBar(job) {
    const { fraction } = timing(job);
    const track = element("div", fraction === null ? "progress-track job-progress is-indeterminate" : "progress-track job-progress");
    const fill = element("div", "progress-fill");
    if (fraction !== null) fill.style.width = `${Math.round(fraction * 1000) / 10}%`;
    track.append(fill);
    return track;
  }

  // A compact block for a node card.
  function card(job) {
    const item = element("li", "prep-item");
    const heading = element("div", "job-heading");
    const copy = element("div", "job-copy");
    copy.append(element("strong", "job-title", title(job)));
    const sub = subtitle(job);
    if (sub) copy.append(element("span", "job-subtitle", sub));
    const badge = stateBadge(job);
    heading.append(copy, element("span", `job-state job-state-${badge.kind}`, badge.label));
    item.append(heading);
    if (job.state === "running") item.append(progressBar(job));
    item.append(detailList(job, ["Wykonuje"]), stopButton(job));
    return item;
  }

  function stopButton(job) {
    const busy = stopping.has(job.id);
    const button = element("button", "settings-command subtitle-action prep-stop", busy ? "Zatrzymywanie…" : "Zatrzymaj");
    button.type = "button";
    button.disabled = busy;
    button.addEventListener("click", () => void stop(job, button));
    return button;
  }

  async function stop(job, button) {
    const name = [title(job), subtitle(job)].filter(Boolean).join(" ");
    if (!window.confirm(`Przerwać przygotowanie pobrania „${name}”?\n\nPobranie zakończy się błędem u każdego, kto na nie czeka. Można je zlecić ponownie.`)) return;
    stopping.add(job.id);
    button.disabled = true;
    button.textContent = "Zatrzymywanie…";
    try {
      const response = await fetch(`/api/jobs/preparations/${encodeURIComponent(job.id)}/cancel`, {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Siloscope-Settings": "1" },
      });
      if (!response.ok) {
        const value = await response.json().catch(() => null);
        throw new Error(value?.error || `HTTP ${response.status}`);
      }
      stopped.add(job.id);
    } catch (error) {
      window.alert(`Nie udało się zatrzymać zadania: ${error.message}`);
    } finally {
      stopping.delete(job.id);
      set(items);
      if (typeof Jobs !== "undefined") void Jobs.refresh();
    }
  }

  function forNode(id) {
    return items.filter(job => job.worker?.kind === "node" && job.worker.node_id != null && String(job.worker.node_id) === String(id)
      && (job.state === "running" || job.state === "retrying"));
  }

  // Keeps the latest list, without jobs already canceled here, and returns it.
  function set(list) {
    items = (Array.isArray(list) ? list : []).filter(job => !stopped.has(job.id));
    window.dispatchEvent(new Event("preparations-change"));
    return items;
  }

  return { set, forNode, card, details, detailList, stopButton, progressBar, stateBadge, title, subtitle, timing, estimatedSize, sizeText, codec, channels, bytes, bitrate, span, element };
})();

if (typeof module !== "undefined") module.exports = Preparations;
