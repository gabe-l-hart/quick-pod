// quick-pod web UI with voice cloning support
const $ = (s, r=document) => r.querySelector(s);
const $$ = (s, r=document) => [...r.querySelectorAll(s)];

const state = {
  episodes: [],
  jobs: [],
  search: "",
  audioFilter: "all", // all | with | without
  sort: "newest",
  creating: null,
  voiceFile: null, // File/Blob for upload or recording
  voiceMode: "default", // default | upload | record
};

// Voice recording state
let recorder = {
  stream: null,
  audioContext: null,
  processor: null,
  source: null,
  analyser: null,
  buffers: [],
  sampleRate: 44100,
  startTime: 0,
  timerId: null,
  animId: null,
  isRecording: false,
};

const api = {
  async get(path) {
    const res = await fetch(path, { headers: { Accept: "application/json" } });
    if (!res.ok) {
      const txt = await res.text();
      throw new Error(`${res.status} ${txt}`);
    }
    return res.json();
  },
  async post(path, body) {
    const res = await fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return { res, data };
  },
  async postForm(path, formData) {
    const res = await fetch(path, {
      method: "POST",
      body: formData,
    });
    const ct = res.headers.get("content-type") || "";
    let data = {};
    if (ct.includes("application/json")) {
      data = await res.json().catch(() => ({}));
    } else {
      const txt = await res.text().catch(() => "");
      data = { error: txt };
    }
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return { res, data };
  },
  del(path) {
    return fetch(path, { method: "DELETE" }).then(async r => {
      const d = await r.json().catch(()=>({}));
      if (!r.ok) throw new Error(d.error || r.statusText);
      return d;
    });
  }
};

function esc(s) { return String(s).replace(/[&<>"']/g, c=>({ "&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;","'":"&#39;" }[c])); }
function timeAgo(iso) {
  if (!iso) return "—";
  const d = new Date(iso);
  const diff = Date.now() - d.getTime();
  const s = Math.floor(diff/1000);
  if (s < 60) return "just now";
  const m = Math.floor(s/60); if (m<60) return `${m}m ago`;
  const h = Math.floor(m/60); if (h<24) return `${h}h ago`;
  const days = Math.floor(h/24); if (days<7) return `${days}d ago`;
  return d.toLocaleDateString();
}
function fmtDuration(sec) {
  if (!sec && sec!==0) return "—";
  const m = Math.floor(sec/60), s = Math.round(sec%60);
  return `${m}:${String(s).padStart(2,"0")}`;
}
function formatBytes(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1024*1024) return `${(n/1024).toFixed(1)} KB`;
  return `${(n/(1024*1024)).toFixed(1)} MB`;
}
function toast(msg, kind="") {
  const wrap = $("#toast-wrap");
  const el = document.createElement("div");
  el.className = `toast ${kind}`;
  el.textContent = msg;
  wrap.appendChild(el);
  setTimeout(()=> el.remove(), 4000);
}

// --- client-side clipboard (user's pastebuffer, NOT server) ---
// navigator.clipboard requires a SecureContext (https:// or localhost).
// On http://192.168.x.x LAN dev servers isSecureContext === false, so the
// Async Clipboard API is unavailable and we must fall back synchronously to
// document.execCommand('copy') which still works in insecure contexts, but
// only if called *synchronously* inside the click handler's user activation.
function tryExecCopy(text) {
  // Strategy 1: hidden textarea — most reliable for insecure http://
  try {
    const ta = document.createElement("textarea");
    ta.value = text;
    // don't use display:none; keep it selectable
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.top = "0";
    ta.style.left = "0";
    ta.style.width = "2em";
    ta.style.height = "2em";
    ta.style.padding = "0";
    ta.style.border = "none";
    ta.style.outline = "none";
    ta.style.boxShadow = "none";
    ta.style.background = "transparent";
    ta.style.opacity = "0.01";
    document.body.appendChild(ta);
    ta.focus();
    ta.select();
    ta.setSelectionRange(0, 999999);
    const ok = document.execCommand("copy");
    ta.remove();
    if (ok) return true;
  } catch (_) {}
  // Strategy 2: select via Range (works for some browsers when textarea fails)
  try {
    const range = document.createRange();
    const sel = window.getSelection();
    // create temp pre to select
    const div = document.createElement("div");
    div.textContent = text;
    div.style.position = "fixed";
    div.style.top = "0";
    div.style.left = "0";
    div.style.whiteSpace = "pre-wrap";
    div.style.opacity = "0.01";
    document.body.appendChild(div);
    range.selectNodeContents(div);
    sel.removeAllRanges();
    sel.addRange(range);
    const ok2 = document.execCommand("copy");
    sel.removeAllRanges();
    div.remove();
    if (ok2) return true;
  } catch (_) {}
  return false;
}

function showManualCopyDialog(text) {
  // Ultimate fallback for http://pgx / http://192.168.x.x where both
  // navigator.clipboard and execCommand are blocked. Shows the text
  // selected so the user can press Ctrl+C / ⌘C — this always works.
  let dlg = document.getElementById("manual-copy-dlg");
  if (!dlg) {
    dlg = document.createElement("div");
    dlg.id = "manual-copy-dlg";
    dlg.style.cssText = "position:fixed;inset:0;z-index:9999;background:rgba(0,0,0,0.45);backdrop-filter:blur(4px);display:flex;align-items:center;justify-content:center;padding:20px";
    dlg.innerHTML = `<div style="background:var(--bg-elevated, #fff);border:1px solid var(--border, #e7e5e4);border-radius:16px;max-width:720px;width:100%;max-height:80vh;display:flex;flex-direction:column;box-shadow:0 10px 30px rgba(0,0,0,0.2)">
      <div style="padding:16px 18px;border-bottom:1px solid var(--border, #e7e5e4);display:flex;justify-content:space-between;align-items:center;gap:12px">
        <strong style="font-size:14px">Copy manually — press Ctrl+C / ⌘C</strong>
        <button type="button" id="manual-copy-close" class="btn btn-ghost btn-sm">Close</button>
      </div>
      <div style="padding:14px;display:flex;flex-direction:column;gap:8px;min-height:0;flex:1">
        <div style="font-size:12px;color:var(--text-muted, #78716c)">Browser blocked automatic copy on insecure <code>http://</code> (e.g. <code>http://pgx:9696</code>). Text is selected below — copy with <span class="kbd">Ctrl+C</span> then <span class="kbd">Esc</span> to close.</div>
        <textarea id="manual-copy-ta" readonly style="width:100%;flex:1;min-height:220px;max-height:50vh;padding:12px;border:1px solid var(--border, #e7e5e4);border-radius:10px;background:var(--bg, #fcfcf9);font-family:var(--font-mono, monospace);font-size:12.5px;white-space:pre;overflow:auto;resize:vertical"></textarea>
        <div style="display:flex;gap:8px;justify-content:flex-end"><button type="button" id="manual-copy-select" class="btn btn-ghost btn-sm">Select all</button><button type="button" id="manual-copy-done" class="btn btn-primary btn-sm">Done</button></div>
      </div>
    </div>`;
    document.body.appendChild(dlg);
    const close = () => { dlg.style.display = "none"; };
    dlg.addEventListener("click", (e) => { if (e.target === dlg) close(); });
    dlg.querySelector("#manual-copy-close").addEventListener("click", close);
    dlg.querySelector("#manual-copy-done").addEventListener("click", close);
    dlg.querySelector("#manual-copy-select").addEventListener("click", () => {
      const ta = dlg.querySelector("#manual-copy-ta");
      ta.focus(); ta.select(); ta.setSelectionRange(0, 999999);
    });
    document.addEventListener("keydown", (e) => {
      if (dlg.style.display !== "none" && e.key === "Escape") close();
    });
  }
  const ta = dlg.querySelector("#manual-copy-ta");
  ta.value = text;
  dlg.style.display = "flex";
  // select on next frame so dialog is visible
  requestAnimationFrame(() => {
    ta.focus(); ta.select(); ta.setSelectionRange(0, 999999);
  });
}

function copyToClipboard(text, btn) {
  if (typeof text === "function") {
    try { text = text(); } catch { text = ""; }
  }
  text = text == null ? "" : String(text);
  if (!text) { toast("Nothing to copy", "error"); return; }
  const label = btn ? btn.textContent : "";
  const markOk = () => {
    if (btn) {
      const prev = btn.textContent;
      btn.textContent = "✓ Copied";
      btn.classList.add("copied");
      setTimeout(()=> { btn.textContent = prev; btn.classList.remove("copied"); }, 1400);
    }
    toast("Copied to clipboard", "success");
  };
  const markFail = (msg) => {
    toast(msg || "Copy failed", "error");
    if (btn) {
      btn.textContent = "Copy failed";
      setTimeout(()=> btn.textContent = label, 1500);
    }
    // Show manual dialog so http://pgx LAN users can still copy
    showManualCopyDialog(text);
  };

  // Fast path for insecure LAN (http://192.168.x.x or http://pgx:9696):
  // isSecureContext === false for single-label DNS names, so do the sync
  // fallback *immediately* while we still have user activation. Don't await.
  const canUseAsyncClipboard = !!(navigator.clipboard && navigator.clipboard.writeText && window.isSecureContext);
  if (!canUseAsyncClipboard) {
    if (tryExecCopy(text)) {
      markOk();
      return;
    }
    // execCommand failed (common on newer Chrome over http://) — try async
    // anyway; some browsers still expose clipboard even when isSecureContext
    // is false, and it may prompt.
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(markOk).catch((e) => markFail(e && e.message ? e.message : "Copy blocked on http:// — use the manual copy dialog (Ctrl+C)"));
      return;
    }
    markFail(`Copy blocked on insecure http:// — use manual copy (Ctrl+C). Tip: https:// or http://localhost is fully trusted for auto-copy.`);
    return;
  }

  // Secure context: prefer async API, fall back to execCommand on failure.
  navigator.clipboard.writeText(text).then(markOk).catch(() => {
    if (tryExecCopy(text)) markOk();
    else markFail("Copy failed — permission denied");
  });
}

function makePreCopyButton(getText) {
  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "copy-btn";
  btn.textContent = "⧉ Copy";
  btn.title = "Copy to clipboard";
  btn.addEventListener("click", () => {
    const text = typeof getText === "function" ? getText() : getText;
    copyToClipboard(text, btn);
  });
  return btn;
}

function enhanceCopyButtons(root) {
  if (!root) return;
  // Wrap each <pre class="pre"> with a .pre-wrap + copy button (if not already)
  root.querySelectorAll("pre.pre").forEach(pre => {
    if (pre.parentElement && pre.parentElement.classList.contains("pre-wrap")) return;
    const wrap = document.createElement("div");
    wrap.className = "pre-wrap";
    pre.parentNode.insertBefore(wrap, pre);
    wrap.appendChild(pre);
    const btn = makePreCopyButton(() => pre.textContent || "");
    wrap.appendChild(btn);
    // label more specific for json vs text
    if (pre.classList.contains("json")) btn.textContent = "⧉ Copy JSON";
  });
  // Add inline copy to each meta-row value (client-side only)
  root.querySelectorAll(".meta-row").forEach(row => {
    const val = row.querySelector(".meta-val");
    if (!val || val.querySelector(".meta-copy-btn")) return;
    // avoid adding to rows that are just "—" or empty, but still add for consistency
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "meta-copy-btn";
    btn.textContent = "Copy";
    btn.title = "Copy field to clipboard";
    btn.addEventListener("click", () => {
      // Copy the visible text of the value, excluding the button itself
      // Clone without the button to get clean text
      const clone = val.cloneNode(true);
      const existing = clone.querySelector(".meta-copy-btn");
      if (existing) existing.remove();
      const text = (clone.innerText || clone.textContent || "").trim();
      copyToClipboard(text, btn);
    });
    val.appendChild(btn);
  });
}

// Header health
async function checkHealth() {
  try {
    const h = await api.get("/api/health");
    $("#health-dot").classList.remove("offline");
    $("#health-text").textContent = `online · ${h.out_dir?.split("/").pop() || "ready"}`;
    // Update duration input hints from server config (defaults: 20 / max 60)
    const durInput = $("#duration_minutes");
    if (durInput && h.default_duration) {
      durInput.placeholder = String(h.default_duration);
      const hint = durInput.parentElement?.querySelector(".hint");
      if (hint && h.max_duration) {
        durInput.max = String(h.max_duration);
        hint.innerHTML = `Target spoken length in minutes. Controls word budget (<code>minutes × wpm</code>). Default <code>${h.default_duration} min</code>, max <code>${h.max_duration} min</code>. Leave empty for default.`;
      }
    }
    if (durInput && h.max_duration) durInput.max = String(h.max_duration);
  } catch {
    $("#health-dot").classList.add("offline");
    $("#health-text").textContent = "offline";
  }
}

// Stats
function renderStats() {
  const total = state.episodes.length;
  const withAudio = state.episodes.filter(e=>e.has_audio).length;
  const pass = state.episodes.filter(e=>e.verdict_pass===true).length;
  $("#stat-total").textContent = total;
  $("#stat-audio").textContent = withAudio;
  $("#stat-pass").textContent = total ? `${pass}/${total}` : "—";
  $("#stat-jobs").textContent = state.jobs.filter(j=>j.status==="running"||j.status==="pending").length || "0";
}

// Catalog
function filteredEpisodes() {
  let list = [...state.episodes];
  const q = state.search.trim().toLowerCase();
  if (q) {
    list = list.filter(e =>
      (e.topic && e.topic.toLowerCase().includes(q)) ||
      (e.episode_id && e.episode_id.toLowerCase().includes(q)) ||
      (e.slug && e.slug.toLowerCase().includes(q))
    );
  }
  if (state.audioFilter === "with") list = list.filter(e=>e.has_audio);
  if (state.audioFilter === "without") list = list.filter(e=>!e.has_audio);
  if (state.sort === "newest") list.sort((a,b)=> (b.generated_at||"").localeCompare(a.generated_at||""));
  if (state.sort === "oldest") list.sort((a,b)=> (a.generated_at||"").localeCompare(b.generated_at||""));
  if (state.sort === "words") list.sort((a,b)=> (b.word_count||0)-(a.word_count||0));
  if (state.sort === "duration") list.sort((a,b)=> (b.audio_seconds||b.duration_sec||0)-(a.audio_seconds||a.duration_sec||0));
  return list;
}

function episodeCard(ep) {
  const verdictClass = ep.verdict_pass===true ? "pass" : ep.verdict_pass===false ? "fail" : "none";
  const badge = ep.verdict_pass===true ? `<span class="badge pass">● pass</span>` : ep.verdict_pass===false ? `<span class="badge fail">● fail</span>` : `<span class="badge">pending</span>`;
  const audioBadge = ep.has_audio ? `<span class="badge audio">♫ ${esc(ep.audio_format||"audio")}</span>` : `<span class="badge noaudio">no audio</span>`;
  const voiceBadge = ep.has_voice_sample ? `<span class="badge" style="background:#fef3c7;border-color:#fde68a;color:#92400e">🎙 voice</span>` : "";
  const audio = ep.has_audio ? `
    <div class="ep-audio">
      <audio controls preload="none" src="/api/episodes/${encodeURIComponent(ep.episode_id)}/audio"></audio>
      <div class="ep-audio-links">
        <a href="/api/episodes/${encodeURIComponent(ep.episode_id)}/audio" target="_blank">direct</a>
        <a href="/api/episodes/${encodeURIComponent(ep.episode_id)}/stream" target="_blank">stream</a>
        <a href="/api/episodes/${encodeURIComponent(ep.episode_id)}/ws" title="ws://">ws</a>
        ${ep.has_voice_sample ? `<a href="/api/episodes/${encodeURIComponent(ep.episode_id)}/voice" target="_blank" title="Voice sample used">voice</a>` : ""}
        <span style="margin-left:auto;color:var(--text-faint)">${fmtDuration(ep.audio_seconds||ep.duration_sec)} · ${ep.word_count||"?"} words</span>
      </div>
    </div>` : `<div style="font-size:12px;color:var(--text-faint);padding:6px 0;">No audio yet — ${ep.dry_run ? "dry-run" : "awaiting render"}</div>`;

  return `<article class="ep-card" data-id="${esc(ep.episode_id)}">
    <div class="ep-topbar ${verdictClass}"></div>
    <div class="ep-body">
      <div class="ep-title" title="${esc(ep.topic||ep.episode_id)}">${esc(ep.topic||ep.episode_id)}</div>
      <div class="ep-id"><code>${esc(ep.episode_id)}</code> <span>· ${timeAgo(ep.generated_at)}</span></div>
      <div class="ep-meta">${badge} ${audioBadge} ${voiceBadge} ${ep.iterations ? `<span class="badge">${ep.iterations} iters</span>` : ""}</div>
      <div class="ep-stats">
        <span><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/></svg> ${esc(ep.sources_count ?? 0)} sources</span>
        <span><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/></svg> ${esc(ep.iterations ?? 0)} passes</span>
        <span title="${esc(ep.prompt_hash||"")}"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><rect x="3" y="11" width="18" height="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/></svg> ${esc((ep.prompt_hash||"").slice(0,8))}</span>
      </div>
      ${audio}
      <div class="ep-actions">
        <button class="btn btn-ghost btn-sm" data-action="details">Details</button>
        <button class="btn btn-ghost btn-sm" data-action="script">Script</button>
        <button class="btn btn-ghost btn-sm" data-action="delete" style="margin-left:auto;color:var(--danger)">Delete</button>
      </div>
    </div>
  </article>`;
}

function renderCatalog() {
  const list = filteredEpisodes();
  const catalog = $("#catalog");
  const empty = $("#empty");
  $("#count-label").textContent = `${list.length} of ${state.episodes.length} episodes`;

  if (!state.episodes.length) {
    catalog.innerHTML = "";
    empty.hidden = false;
    empty.innerHTML = `<h3>No episodes yet</h3><p>Create your first podcast with the “New Episode” button. Try mock mode for an instant offline preview.</p>`;
    return;
  }
  if (!list.length) {
    catalog.innerHTML = "";
    empty.hidden = false;
    empty.innerHTML = `<h3>No matches</h3><p>Try a different search or filter.</p>`;
    return;
  }
  empty.hidden = true;
  catalog.innerHTML = list.map(episodeCard).join("");

  // attach handlers
  catalog.querySelectorAll(".ep-card").forEach(card => {
    const id = card.dataset.id;
    card.querySelector('[data-action="details"]').addEventListener("click", ()=> openDetail(id));
    card.querySelector('[data-action="script"]').addEventListener("click", ()=> openDetail(id, "script"));
    card.querySelector('[data-action="delete"]').addEventListener("click", async (e)=>{
      e.stopPropagation();
      if (!confirm(`Delete episode ${id}? This removes the directory on disk.`)) return;
      try { await api.del(`/api/episodes/${encodeURIComponent(id)}`); toast(`Deleted ${id}`, "success"); await refresh(); }
      catch(err){ toast(String(err), "error"); }
    });
    // clicking card body also opens details (but not audio controls)
    card.addEventListener("click", (e)=>{
      if (e.target.closest("audio, button, a")) return;
      openDetail(id);
    });
  });
}

async function refresh() {
  try {
    const params = new URLSearchParams();
    if (state.audioFilter === "with") params.set("has_audio", "true");
    if (state.audioFilter === "without") params.set("has_audio", "false");
    const qs = params.toString();
    const data = await api.get(`/api/episodes${qs ? "?"+qs : ""}`);
    state.episodes = data.episodes || [];
  } catch (e) {
    toast("Failed to load episodes: "+e.message, "error");
  }
  try {
    const j = await api.get("/api/jobs");
    state.jobs = j.jobs || [];
    renderJobs();
  } catch {}
  renderStats();
  renderCatalog();
}

// Jobs strip
function renderJobs() {
  const running = state.jobs.filter(j=> j.status==="running"||j.status==="pending").slice(0,3);
  const el = $("#jobs-strip");
  if (!running.length) { el.hidden = true; return; }
  el.hidden = false;
  el.innerHTML = running.map(j=> `<div class="job-pill"><span class="job-status ${j.status}">${j.status}</span> <code>${esc(j.episode_id||j.id.slice(0,8))}</code> ${esc(j.topic?.slice(0,40)||"")}${j.has_voice_sample ? ' 🎙' : ''}</div>`).join("");
}

// Voice helpers
function updateVoiceUI() {
  const mode = state.voiceMode;
  $("#voice-upload-panel").hidden = mode !== "upload";
  $("#voice-record-panel").hidden = mode !== "record";
  // Highlight selected radio card
  $$(".radio-card").forEach(card => {
    const input = card.querySelector("input");
    if (input.value === mode) {
      card.style.borderColor = "var(--accent)";
      card.style.background = "var(--accent-light)";
    } else {
      card.style.borderColor = "var(--border)";
      card.style.background = "var(--bg-elevated)";
    }
  });
  updateVoicePreviewButton();
}

function updateVoicePreviewButton() {
  const btn = $("#voice-preview-btn");
  const hasVoice = !!state.voiceFile;
  btn.hidden = !hasVoice;
  if (!hasVoice) {
    $("#voice-preview-audio").hidden = true;
    $("#voice-preview-audio").src = "";
    $("#voice-preview-status").textContent = "";
  }
}

function formatTime(sec) {
  const m = Math.floor(sec/60), s = Math.floor(sec%60);
  return `${m}:${String(s).padStart(2,"0")}`;
}

async function getAudioDuration(blob) {
  return new Promise((resolve) => {
    const url = URL.createObjectURL(blob);
    const audio = new Audio();
    audio.preload = "metadata";
    audio.onloadedmetadata = () => {
      const dur = audio.duration;
      URL.revokeObjectURL(url);
      resolve(dur);
    };
    audio.onerror = () => {
      URL.revokeObjectURL(url);
      resolve(0);
    };
    audio.src = url;
  });
}

function handleVoiceFile(file) {
  const errEl = $("#voice-upload-error");
  errEl.hidden = true;
  errEl.textContent = "";
  if (!file) return;
  if (file.size > 10*1024*1024) {
    errEl.textContent = `File too large: ${formatBytes(file.size)} (max 10 MB)`;
    errEl.hidden = false;
    return;
  }
  // Basic type check
  if (!file.type.startsWith("audio/") && !file.name.match(/\.(wav|mp3|m4a|aac|ogg|flac)$/i)) {
    // Still allow, but warn
  }
  state.voiceFile = file;
  const url = URL.createObjectURL(file);
  const audio = $("#voice-upload-audio");
  audio.src = url;
  $("#voice-upload-preview").hidden = false;
  updateVoicePreviewButton();
  // Get duration
  getAudioDuration(file).then(dur => {
    const info = `${esc(file.name)} · ${formatBytes(file.size)} · ${dur ? fmtDuration(dur) : "unknown duration"}`;
    $("#voice-upload-info").innerHTML = info + (dur > 30 ? ` <span style="color:var(--danger)">too long (max 0:30)</span>` : "");
    if (dur > 30) {
      errEl.textContent = `Sample too long: ${fmtDuration(dur)} (max 0:30) — please trim to ≤30s`;
      errEl.hidden = false;
    }
  });
  // Also try to show preview button
  $("#voice-preview-status").textContent = "";
}

// WAV encoding for mic recording
function encodeWAV(samples, sampleRate) {
  const buffer = new ArrayBuffer(44 + samples.length * 2);
  const view = new DataView(buffer);
  function writeString(offset, str) {
    for (let i=0;i<str.length;i++) view.setUint8(offset+i, str.charCodeAt(i));
  }
  writeString(0, 'RIFF');
  view.setUint32(4, 36 + samples.length * 2, true);
  writeString(8, 'WAVE');
  writeString(12, 'fmt ');
  view.setUint32(16, 16, true);
  view.setUint16(20, 1, true); // PCM
  view.setUint16(22, 1, true); // channels
  view.setUint32(24, sampleRate, true);
  view.setUint32(28, sampleRate * 2, true); // byte rate
  view.setUint16(32, 2, true); // block align
  view.setUint16(34, 16, true); // bits
  writeString(36, 'data');
  view.setUint32(40, samples.length * 2, true);
  let offset = 44;
  for (let i=0;i<samples.length;i++,offset+=2) {
    const s = Math.max(-1, Math.min(1, samples[i]));
    view.setInt16(offset, s < 0 ? s * 0x8000 : s * 0x7FFF, true);
  }
  return new Blob([view], { type: 'audio/wav' });
}

function initVoice() {
  // Mode switching
  $$('input[name="voice_mode"]').forEach(radio => {
    radio.addEventListener("change", (e) => {
      state.voiceMode = e.target.value;
      updateVoiceUI();
      // Clear other mode's data if switching away
      if (state.voiceMode !== "upload") {
        // keep file but not active? We clear voiceFile if it came from upload and we're now in record/default
        // Actually we should clear voiceFile when switching modes to avoid confusion
        // But if user switches back, they can re-select
      }
      if (state.voiceMode === "default") {
        state.voiceFile = null;
        updateVoicePreviewButton();
        $("#voice-preview-audio").hidden = true;
      } else if (state.voiceMode === "upload") {
        // If we have a recorded blob, clear it when going to upload
        if (state.voiceFile && state.voiceFile._fromRecord) {
          state.voiceFile = null;
          $("#voice-record-preview").hidden = true;
        }
        updateVoicePreviewButton();
      } else if (state.voiceMode === "record") {
        if (state.voiceFile && !state.voiceFile._fromRecord) {
          // file from upload, keep but don't use for record mode until new recording
          // Clear for record mode to require new recording
          // We keep upload file stored separately? For simplicity, clear voiceFile when entering record mode
          // User can switch back to upload to see it again, but we need to remember
          // Let's store upload file separately
        }
        updateVoicePreviewButton();
      }
    });
  });
  updateVoiceUI();

  // File input
  $("#voice-file").addEventListener("change", (e) => {
    const file = e.target.files[0];
    if (file) handleVoiceFile(file);
  });
  $("#voice-upload-clear").addEventListener("click", () => {
    state.voiceFile = null;
    $("#voice-file").value = "";
    $("#voice-upload-preview").hidden = true;
    $("#voice-upload-audio").src = "";
    $("#voice-upload-info").textContent = "";
    $("#voice-upload-error").hidden = true;
    updateVoicePreviewButton();
  });
  // Allow clicking label to trigger file picker (already via for attribute)
  // Also handle drag & drop on voice box
  const voiceBox = $(".voice-box");
  if (voiceBox) {
    voiceBox.addEventListener("dragover", (e) => { if (state.voiceMode === "upload") { e.preventDefault(); voiceBox.style.borderColor = "var(--accent)"; }});
    voiceBox.addEventListener("dragleave", () => { voiceBox.style.borderColor = ""; });
    voiceBox.addEventListener("drop", (e) => {
      if (state.voiceMode !== "upload") return;
      e.preventDefault();
      voiceBox.style.borderColor = "";
      const file = e.dataTransfer.files[0];
      if (file) handleVoiceFile(file);
    });
  }

  // Recording
  const recordBtn = $("#record-btn");
  const timerEl = $("#record-timer");
  const statusEl = $("#record-status");
  const canvas = $("#record-canvas");
  const levelBar = $("#record-level-bar");
  const levelWrap = $("#record-level");

  async function startRecording() {
    const errEl = $("#record-error");
    errEl.hidden = true;
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true, sampleRate: 24000 } });
      recorder.stream = stream;
      const ac = new (window.AudioContext || window.webkitAudioContext)({ sampleRate: 24000 });
      recorder.audioContext = ac;
      recorder.sampleRate = ac.sampleRate;
      recorder.buffers = [];
      recorder.startTime = Date.now();

      const source = ac.createMediaStreamSource(stream);
      const analyser = ac.createAnalyser();
      analyser.fftSize = 256;
      source.connect(analyser);
      recorder.analyser = analyser;

      // Use ScriptProcessor for capturing PCM (deprecated but widely supported)
      const processor = ac.createScriptProcessor(4096, 1, 1);
      processor.onaudioprocess = (e) => {
        if (!recorder.isRecording) return;
        const data = e.inputBuffer.getChannelData(0);
        recorder.buffers.push(new Float32Array(data));
      };
      source.connect(processor);
      processor.connect(ac.destination);
      recorder.source = source;
      recorder.processor = processor;

      recorder.isRecording = true;
      recordBtn.textContent = "■ Stop";
      recordBtn.classList.remove("btn-primary");
      recordBtn.classList.add("btn-ghost");
      recordBtn.style.borderColor = "var(--danger)";
      recordBtn.style.color = "var(--danger)";
      statusEl.textContent = "Recording… speak clearly, 5–15s ideal";
      statusEl.style.color = "var(--danger)";
      canvas.style.display = "block";
      levelWrap.style.display = "block";
      $("#voice-record-preview").hidden = true;

      // Timer
      recorder.timerId = setInterval(() => {
        const elapsed = (Date.now() - recorder.startTime)/1000;
        timerEl.textContent = `${formatTime(elapsed)} / 0:30`;
        if (elapsed >= 30) {
          stopRecording();
        }
      }, 100);

      // Level + waveform animation
      const ctx = canvas.getContext("2d");
      function draw() {
        if (!recorder.isRecording) return;
        const dataArray = new Uint8Array(analyser.frequencyBinCount);
        analyser.getByteFrequencyData(dataArray);
        let sum = 0;
        for (let i=0;i<dataArray.length;i++) sum += dataArray[i];
        const avg = sum / dataArray.length;
        const pct = Math.min(100, (avg/128)*100);
        levelBar.style.width = pct + "%";

        // Waveform
        const timeData = new Uint8Array(analyser.fftSize);
        analyser.getByteTimeDomainData(timeData);
        ctx.clearRect(0,0,canvas.width,canvas.height);
        ctx.fillStyle = getComputedStyle(document.documentElement).getPropertyValue('--bg').trim() || '#fcfcf9';
        ctx.fillRect(0,0,canvas.width,canvas.height);
        ctx.strokeStyle = getComputedStyle(document.documentElement).getPropertyValue('--accent').trim() || '#ea580c';
        ctx.lineWidth = 1.5;
        ctx.beginPath();
        const slice = canvas.width / timeData.length;
        let x = 0;
        for (let i=0;i<timeData.length;i++) {
          const v = timeData[i]/128 - 1;
          const y = v * canvas.height/2 + canvas.height/2;
          if (i===0) ctx.moveTo(x,y);
          else ctx.lineTo(x,y);
          x += slice;
        }
        ctx.stroke();
        recorder.animId = requestAnimationFrame(draw);
      }
      draw();

    } catch (err) {
      errEl.textContent = `Mic error: ${err.message || err}. Check permissions and try again.`;
      errEl.hidden = false;
      statusEl.textContent = "";
    }
  }

  function stopRecording() {
    if (!recorder.isRecording) return;
    recorder.isRecording = false;
    clearInterval(recorder.timerId);
    cancelAnimationFrame(recorder.animId);
    timerEl.textContent = "0:00 / 0:30";
    statusEl.textContent = "Processing…";
    statusEl.style.color = "";
    recordBtn.textContent = "● Record";
    recordBtn.classList.add("btn-primary");
    recordBtn.classList.remove("btn-ghost");
    recordBtn.style.borderColor = "";
    recordBtn.style.color = "";
    levelWrap.style.display = "none";
    levelBar.style.width = "0";

    try {
      if (recorder.processor) {
        recorder.processor.disconnect();
        recorder.processor.onaudioprocess = null;
      }
      if (recorder.source) recorder.source.disconnect();
      if (recorder.audioContext) {
        // keep for sampleRate, but close stream
      }
      if (recorder.stream) {
        recorder.stream.getTracks().forEach(t => t.stop());
      }
    } catch {}

    // Concatenate buffers
    const totalLen = recorder.buffers.reduce((a,b)=>a+b.length,0);
    const flat = new Float32Array(totalLen);
    let offset = 0;
    for (const b of recorder.buffers) {
      flat.set(b, offset);
      offset += b.length;
    }
    // Encode to WAV
    const blob = encodeWAV(flat, recorder.sampleRate);
    blob._fromRecord = true;
    state.voiceFile = blob;
    const url = URL.createObjectURL(blob);
    const audio = $("#voice-record-audio");
    audio.src = url;
    $("#voice-record-preview").hidden = false;
    // Close audio context
    if (recorder.audioContext) {
      recorder.audioContext.close().catch(()=>{});
      recorder.audioContext = null;
    }
    recorder.buffers = [];
    // Duration info
    getAudioDuration(blob).then(dur => {
      $("#voice-record-info").textContent = `${formatBytes(blob.size)} · ${dur ? fmtDuration(dur) : "unknown"} · ${recorder.sampleRate} Hz mono`;
      statusEl.textContent = dur < 2 ? "Too short — try 5–15s" : "Ready ✓";
      if (dur > 30) {
        $("#record-error").textContent = `Too long: ${fmtDuration(dur)} (max 0:30)`;
        $("#record-error").hidden = false;
      }
    });
    updateVoicePreviewButton();
    canvas.style.display = "none";
  }

  recordBtn.addEventListener("click", () => {
    if (recorder.isRecording) {
      stopRecording();
    } else {
      startRecording();
    }
  });
  $("#voice-record-clear").addEventListener("click", () => {
    state.voiceFile = null;
    $("#voice-record-preview").hidden = true;
    $("#voice-record-audio").src = "";
    $("#voice-record-info").textContent = "";
    $("#record-error").hidden = true;
    statusEl.textContent = "";
    updateVoicePreviewButton();
  });

  // Check for mic support
  if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
    const errEl = $("#record-error");
    errEl.textContent = "Mic recording not supported in this browser. Try Chrome/Edge/Firefox with HTTPS.";
    errEl.hidden = false;
    recordBtn.disabled = true;
  }

  // Preview cloned voice
  $("#voice-preview-btn").addEventListener("click", async () => {
    const btn = $("#voice-preview-btn");
    const status = $("#voice-preview-status");
    const audio = $("#voice-preview-audio");
    if (!state.voiceFile) {
      toast("No voice sample selected", "error");
      return;
    }
    btn.disabled = true;
    btn.textContent = "⏳ Previewing…";
    status.textContent = "Sending to TTS…";
    audio.hidden = true;
    try {
      const form = new FormData();
      form.append("voice_sample", state.voiceFile, state.voiceFile.name || "voice.wav");
      const transcript = $("#voice-text").value.trim();
      if (transcript) form.append("voice_sample_text", transcript);
      // Use default preview text, or allow user to customize? For now default
      form.append("text", "Hello, this is a preview of your cloned voice. If this sounds good, create the episode to hear the full podcast.");
      const res = await fetch("/api/voice/preview", { method: "POST", body: form });
      if (!res.ok) {
        const errData = await res.json().catch(()=>({error: res.statusText}));
        throw new Error(errData.error || `HTTP ${res.status}`);
      }
      const blob = await res.blob();
      const url = URL.createObjectURL(blob);
      audio.src = url;
      audio.hidden = false;
      audio.play().catch(()=>{});
      status.textContent = "Playing preview ✓";
      status.style.color = "var(--success)";
      toast("Preview ready", "success");
    } catch (err) {
      status.textContent = `Preview failed: ${err.message}`;
      status.style.color = "var(--danger)";
      toast(String(err.message), "error");
    } finally {
      btn.disabled = false;
      btn.textContent = "▶ Preview cloned voice";
    }
  });

  // Voice text input may affect preview, but no auto-preview
}

// Create form
function initCreate() {
  const panel = $("#create-panel");
  const body = $("#create-body");
  const toggle = $("#toggle-create");
  toggle.addEventListener("click", ()=>{
    const hidden = body.classList.contains("hidden");
    body.classList.toggle("hidden", !hidden);
    toggle.querySelector(".chev").style.transform = hidden ? "rotate(180deg)" : "";
    if (hidden) $("#topic").focus();
  });
  $("#new-btn").addEventListener("click", ()=>{
    body.classList.remove("hidden");
    toggle.querySelector(".chev").style.transform = "rotate(180deg)";
    $("#topic").focus();
    window.scrollTo({ top: 0, behavior: "smooth" });
  });

  $("#add-doc").addEventListener("click", addDocRow);
  function addDocRow(val="") {
    const row = document.createElement("div");
    row.className = "doc-row";
    row.innerHTML = `<input class="input" placeholder="arXiv ID, URL, or local path (e.g. 1706.03762) " value="${esc(val)}"><button type="button" class="btn btn-ghost btn-icon" title="Remove">×</button>`;
    row.querySelector("button").addEventListener("click", ()=> row.remove());
    $("#docs-list").appendChild(row);
  }
  addDocRow();

  initVoice();

  // Duration: validate on input
  const durInput = $("#duration_minutes");
  if (durInput) {
    durInput.addEventListener("input", () => {
      const v = durInput.value.trim();
      if (v === "") { durInput.setCustomValidity(""); return; }
      const n = parseInt(v, 10);
      const max = parseInt(durInput.max || "60", 10);
      if (isNaN(n) || n < 1 || n > max) durInput.setCustomValidity(`Enter 1–${max} minutes`);
      else durInput.setCustomValidity("");
    });
  }

  $("#create-form").addEventListener("submit", async (e)=>{
    e.preventDefault();
    const topic = $("#topic").value.trim();
    if (!topic) { toast("Topic is required", "error"); $("#topic").focus(); return; }
    const docs = [...$("#docs-list").querySelectorAll("input")].map(i=>i.value.trim()).filter(Boolean);
    const voiceMode = state.voiceMode;
    const voiceText = $("#voice-text").value.trim();
    const hasVoice = voiceMode !== "default" && state.voiceFile;
    // Duration: parse and validate (default 20, max from server config or 60)
    let durationMinutes = null;
    const durRaw = $("#duration_minutes")?.value.trim();
    if (durRaw) {
      const n = parseInt(durRaw, 10);
      const max = parseInt($("#duration_minutes")?.max || "60", 10);
      if (isNaN(n) || n < 1 || n > max) {
        toast(`Duration must be 1–${max} minutes`, "error");
        $("#duration_minutes").focus();
        return;
      }
      durationMinutes = n;
    }
    // Validate voice duration if needed
    if (voiceMode !== "default" && hasVoice) {
      if (state.voiceFile.size > 10*1024*1024) {
        toast("Voice sample too large (max 10 MB)", "error");
        return;
      }
    }
    // Build payload – use FormData if voice present, else JSON
    let useForm = hasVoice;
    $("#create-btn").disabled = true;
    $("#create-btn").textContent = "Creating…";
    $("#create-hint").textContent = "";
    try {
      let data;
      if (useForm) {
        const form = new FormData();
        form.append("topic", topic);
        docs.forEach(d => form.append("docs", d));
        if ($("#dry_run").checked) form.append("dry_run", "true");
        if ($("#mock").checked) form.append("mock", "true");
        if ($("#force").checked) form.append("force", "true");
        if ($("#force_render").checked) form.append("force_render", "true");
        const upd = $("#update_phase").value;
        if (upd) form.append("update_phase", upd);
        // Voice
        if (durationMinutes !== null) form.append("duration_minutes", String(durationMinutes));
        form.append("voice_sample", state.voiceFile, state.voiceFile.name || "voice.wav");
        if (voiceText) form.append("voice_sample_text", voiceText);
        const resp = await api.postForm("/api/episodes", form);
        data = resp.data;
      } else {
        const payload = {
          topic,
          docs: docs.length ? docs : undefined,
          dry_run: $("#dry_run").checked || undefined,
          mock: $("#mock").checked || undefined,
          force: $("#force").checked || undefined,
          force_render: $("#force_render").checked || undefined,
          update_phase: $("#update_phase").value || undefined,
          voice_sample_text: voiceText || undefined,
          duration_minutes: durationMinutes || undefined,
        };
        const resp = await api.post("/api/episodes", payload);
        data = resp.data;
      }
      const durNote = durationMinutes ? ` · ${durationMinutes} min` : "";
      toast(`Queued ${data.episode_id}${hasVoice ? " with custom voice 🎙" : ""}${durNote}`, "success");
      startJobPoll(data.job_id, data.episode_id);
      $("#topic").value = "";
      $("#docs-list").innerHTML = ""; addDocRow();
      // Keep voice file for next creation? Clear it for now to avoid accidental reuse
      // But user might want to reuse; we keep it until they change mode
      await refresh();
    } catch (err) {
      $("#create-hint").textContent = String(err.message || err);
      $("#create-hint").style.color = "var(--danger)";
      toast(String(err.message||err), "error");
    } finally {
      $("#create-btn").disabled = false;
      $("#create-btn").textContent = "Create episode";
    }
  });

  $("#cancel-create").addEventListener("click", ()=>{
    body.classList.add("hidden");
    toggle.querySelector(".chev").style.transform = "";
  });
}

let pollTimer = null;
let logFollow = true;
let logJumpArmed = false;

function isNearBottom(el, threshold = 32) {
  return el.scrollHeight - el.scrollTop - el.clientHeight <= threshold;
}

function updateLogJumpVisibility() {
  const el = $("#job-logs");
  const btn = $("#log-jump");
  if (!el || !btn) return;
  const near = isNearBottom(el);
  if (near) {
    btn.hidden = true;
    logJumpArmed = false;
  } else if (logJumpArmed) {
    btn.hidden = false;
  }
}

function attachLogScrollHandling() {
  const el = $("#job-logs");
  const btn = $("#log-jump");
  if (!el || el._logScrollAttached) return;
  el._logScrollAttached = true;
  el.addEventListener("scroll", () => {
    logFollow = isNearBottom(el);
    const near = isNearBottom(el);
    if (near) {
      if (btn) btn.hidden = true;
      logJumpArmed = false;
    } else if (logJumpArmed) {
      if (btn) btn.hidden = false;
    }
  });
  if (btn && !btn._logJumpAttached) {
    btn._logJumpAttached = true;
    btn.addEventListener("click", () => {
      logFollow = true;
      logJumpArmed = false;
      btn.hidden = true;
      el.scrollTop = el.scrollHeight;
    });
  }
}

function startJobPoll(jobId, episodeId) {
  const card = $("#job-card");
  card.hidden = false;
  $("#job-title").textContent = `Job ${jobId.slice(0,8)} → ${episodeId}`;
  $("#job-status").textContent = "pending";
  $("#job-status").className = "job-status pending";
  const logEl = $("#job-logs");
  logEl.textContent = "Waiting for job to start…\n";
  logFollow = true;
  logJumpArmed = false;
  let lastLogText = logEl.textContent;
  const jumpBtn = $("#log-jump");
  if (jumpBtn) jumpBtn.hidden = true;
  attachLogScrollHandling();
  requestAnimationFrame(() => { logEl.scrollTop = logEl.scrollHeight; });
  $("#job-card").scrollIntoView({ behavior:"smooth", block:"nearest" });

  async function poll() {
    try {
      const job = await api.get(`/api/jobs/${encodeURIComponent(jobId)}`);
      $("#job-status").textContent = job.status;
      $("#job-status").className = `job-status ${job.status}`;
      if (job.logs?.length) {
        let newText = job.logs.join("\n");
        if (job.error) newText += `\nERROR: ${job.error}\n`;
        if (newText !== lastLogText) {
          const wasAtBottom = isNearBottom(logEl);
          const shouldStick = logFollow && wasAtBottom;
          logEl.textContent = newText;
          lastLogText = newText;
          if (shouldStick) {
            logEl.scrollTop = logEl.scrollHeight;
          } else if (logEl.scrollHeight > logEl.clientHeight && !isNearBottom(logEl)) {
            logJumpArmed = true;
            updateLogJumpVisibility();
          }
        }
      } else if (job.error) {
        const errText = logEl.textContent + `\nERROR: ${job.error}\n`;
        if (errText !== lastLogText) {
          const wasAtBottom = isNearBottom(logEl);
          logEl.textContent = errText;
          lastLogText = errText;
          if (wasAtBottom && logFollow) logEl.scrollTop = logEl.scrollHeight;
          else if (!isNearBottom(logEl)) { logJumpArmed = true; updateLogJumpVisibility(); }
        }
      }
      state.jobs = state.jobs.filter(j=>j.id!==jobId).concat([job]);
      renderStats(); renderJobs();
      if (job.status === "completed") {
        toast(`Completed ${episodeId}`, "success");
        await refresh();
        setTimeout(()=> { card.hidden = true; }, 1500);
        return;
      }
      if (job.status === "failed") {
        toast(`Job failed: ${job.error || jobId}`, "error");
        return;
      }
    } catch (err) {
      const wasAtBottom = isNearBottom(logEl);
      logEl.textContent += `\n[poll error] ${err}\n`;
      lastLogText = logEl.textContent;
      if (wasAtBottom && logFollow) logEl.scrollTop = logEl.scrollHeight;
      else if (!isNearBottom(logEl)) { logJumpArmed = true; updateLogJumpVisibility(); }
    }
    pollTimer = setTimeout(poll, 900);
  }
  poll();
  if (pollTimer) clearTimeout(pollTimer);
  $("#job-close").onclick = () => { card.hidden = true; if(pollTimer) clearTimeout(pollTimer); };
  $("#job-view").onclick = async () => {
    await refresh();
  };
}

// Detail dialog
async function openDetail(id, initialTab="overview") {
  const dlg = $("#detail-dlg");
  $("#detail-title").textContent = "Loading…";
  $("#detail-sub").textContent = id;
  dlg.showModal();
  setTab(initialTab);
  try {
    const detail = await api.get(`/api/episodes/${encodeURIComponent(id)}`);
    $("#detail-title").textContent = detail.topic || detail.episode_id;
    $("#detail-sub").textContent = `${detail.episode_id} · ${detail.prompt_hash} · ${detail.generated_at ? new Date(detail.generated_at).toLocaleString() : ""}`;
    renderDetail(detail);
  } catch (e) {
    $("#detail-title").textContent = "Error";
    const ov = $("#detail-panel-overview");
    ov.innerHTML = `<div class="pre">${esc(String(e))}</div>`;
    enhanceCopyButtons(ov);
  }
}

function renderDetail(d) {
  const verdictPass = d.verdict_pass===true ? `<span class="badge pass">pass</span> ${esc(d.verdict||"")}` : d.verdict_pass===false ? `<span class="badge fail">fail</span> ${esc(d.verdict||"")}` : esc(d.verdict||"—");
  const voiceSection = d.has_voice_sample ? `
    <div class="meta-row"><div class="meta-key">Voice sample</div><div class="meta-val"><span>custom voice <code>${esc(d.voice_format||"wav")}</code> · <a href="/api/episodes/${encodeURIComponent(d.episode_id)}/voice" target="_blank">download</a> · <a href="/api/episodes/${encodeURIComponent(d.episode_id)}/voice" download>save</a></span> · <audio controls preload="none" src="/api/episodes/${encodeURIComponent(d.episode_id)}/voice" style="width:100%;margin-top:6px;flex-basis:100%"></audio></div></div>
  ` : `<div class="meta-row"><div class="meta-key">Voice sample</div><div class="meta-val"><span style="color:var(--text-faint)">default (config <code>tts.speaker_ref</code> or random per chunk)</span></div></div>`;
  $("#detail-panel-overview").innerHTML = `
    <div class="meta-table">
      <div class="meta-row"><div class="meta-key">Episode ID</div><div class="meta-val"><span><code>${esc(d.episode_id)}</code></span></div></div>
      <div class="meta-row"><div class="meta-key">Slug</div><div class="meta-val"><span>${esc(d.slug||"—")}</span></div></div>
      <div class="meta-row"><div class="meta-key">Prompt hash</div><div class="meta-val"><span><code>${esc(d.prompt_hash||"")}</code></span></div></div>
      <div class="meta-row"><div class="meta-key">Topic</div><div class="meta-val"><span>${esc(d.topic||"")}</span></div></div>
      <div class="meta-row"><div class="meta-key">Verdict</div><div class="meta-val"><span>${verdictPass}</span></div></div>
      <div class="meta-row"><div class="meta-key">Iterations</div><div class="meta-val"><span>${esc(d.iterations??"—")}</span></div></div>
      <div class="meta-row"><div class="meta-key">Words / duration</div><div class="meta-val"><span>${esc(d.word_count||"—")} words · ${fmtDuration(d.audio_seconds||d.duration_sec||0)} · ${esc(d.sources_count??0)} sources</span></div></div>
      <div class="meta-row"><div class="meta-key">Generated</div><div class="meta-val"><span>${esc(d.generated_at||"—")}</span></div></div>
      <div class="meta-row"><div class="meta-key">Dir</div><div class="meta-val"><span><code>${esc(d.dir||"")}</code></span></div></div>
      <div class="meta-row"><div class="meta-key">Audio</div><div class="meta-val"><span>${d.has_audio ? `has ${esc(d.audio_format)} · <a href="/api/episodes/${encodeURIComponent(d.episode_id)}/audio" target="_blank">download</a>` : "no audio (dry-run or not yet rendered)"}</span></div></div>
      ${voiceSection}
    </div>
    ${d.has_audio ? `<div style="margin-top:14px" class="ep-audio"><audio controls preload="none" src="/api/episodes/${encodeURIComponent(d.episode_id)}/audio" style="width:100%"></audio></div>` : ""}
    <details style="margin-top:12px"><summary style="cursor:pointer;font-weight:600">Raw meta.json</summary><pre class="pre json">${esc(JSON.stringify(d.meta, null, 2))}</pre></details>
  `;

  const scriptEl = $("#detail-panel-script");
  if (d.script) {
    const md = d.script_md ? `<h4 style="margin:10px 0 6px">Markdown</h4><pre class="pre">${esc(d.script_md)}</pre>` : "";
    scriptEl.innerHTML = `<pre class="pre json">${esc(JSON.stringify(d.script, null, 2))}</pre>${md}`;
  } else if (d.script_md) {
    scriptEl.innerHTML = `<pre class="pre">${esc(d.script_md)}</pre>`;
  } else {
    scriptEl.innerHTML = `<div class="pre">No script yet.</div>`;
  }
  enhanceCopyButtons(scriptEl);

  const researchEl = $("#detail-panel-research");
  if (d.research) {
    researchEl.innerHTML = `<pre class="pre json">${esc(JSON.stringify(d.research, null, 2))}</pre>` + (d.brief_text ? `<h4 style="margin:12px 0 6px">Brief (research.md)</h4><pre class="pre">${esc(d.brief_text)}</pre>` : "");
  } else if (d.brief_text) {
    researchEl.innerHTML = `<pre class="pre">${esc(d.brief_text)}</pre>`;
  } else {
    researchEl.innerHTML = `<div class="pre">No research yet.</div>`;
  }
  enhanceCopyButtons(researchEl);

  const critEl = $("#detail-panel-critique");
  if (d.critique) {
    critEl.innerHTML = `<pre class="pre json">${esc(JSON.stringify(d.critique, null, 2))}</pre>`;
  } else {
    critEl.innerHTML = `<div class="pre">No critique yet.</div>`;
  }
  enhanceCopyButtons(critEl);

  // overview is rendered above — enhance it too
  enhanceCopyButtons($("#detail-panel-overview"));

  loadIterations(d.episode_id);
}

async function loadIterations(id) {
  const el = $("#detail-panel-iterations");
  el.innerHTML = `<div class="pre">Loading…</div>`;
  try {
    const data = await api.get(`/api/episodes/${encodeURIComponent(id)}/iterations`);
    const iters = data.iterations || [];
    if (!iters.length) { el.innerHTML = `<div class="pre">No iterations recorded.</div>`; return; }
    el.innerHTML = iters.map(it=> {
      const n = it.iteration ?? it.iter ?? "?";
      const score = it.critique?.overall_score ?? it.score ?? "";
      const pass = it.critique?.pass ?? it.pass;
      return `<div class="iter-card">
        <h4>Iteration ${esc(n)} ${score!== "" ? `· score ${esc(score)}` : ""} ${pass!==undefined ? (pass? `<span class="badge pass">pass</span>` : `<span class="badge fail">fail</span>`) : ""}</h4>
        <pre class="pre json">${esc(JSON.stringify(it, null, 2))}</pre>
      </div>`;
    }).join("");
    enhanceCopyButtons(el);
  } catch (e) {
    el.innerHTML = `<div class="pre">Failed: ${esc(String(e))}</div>`;
    enhanceCopyButtons(el);
  }
}

function setTab(name) {
  $$(".tab").forEach(t=> t.classList.toggle("active", t.dataset.tab===name));
  $$(".tab-panel").forEach(p=> p.hidden = p.id !== `detail-panel-${name}`);
}

function initTabs() {
  $$(".tab").forEach(tab=> tab.addEventListener("click", ()=> setTab(tab.dataset.tab)));
  $("#detail-close").addEventListener("click", ()=> $("#detail-dlg").close());
  $("#detail-dlg").addEventListener("click", (e)=>{
    if (e.target === $("#detail-dlg")) $("#detail-dlg").close();
  });
}

function initControls() {
  $("#search").addEventListener("input", debounce(e=>{
    state.search = e.target.value;
    renderCatalog();
  }, 200));
  $("#filter-audio").addEventListener("change", e=>{
    state.audioFilter = e.target.value;
    refresh();
  });
  $("#sort").addEventListener("change", e=>{
    state.sort = e.target.value;
    renderCatalog();
  });
  $("#refresh").addEventListener("click", refresh);
  document.addEventListener("keydown", e=>{
    if (e.key === "/" && !e.metaKey && !e.ctrlKey && document.activeElement.tagName !== "INPUT" && document.activeElement.tagName !== "TEXTAREA") {
      e.preventDefault(); $("#search").focus();
    }
    if (e.key === "n" && !e.metaKey && !e.ctrlKey && document.activeElement.tagName !== "INPUT" && document.activeElement.tagName !== "TEXTAREA") {
      $("#new-btn").click();
    }
    if (e.key === "Escape") {
      if ($("#detail-dlg").open) $("#detail-dlg").close();
    }
  });
}

function debounce(fn, ms){ let t; return (...a)=>{ clearTimeout(t); t=setTimeout(()=>fn(...a), ms); }; }

// Init
document.addEventListener("DOMContentLoaded", async ()=>{
  initCreate();
  initTabs();
  initControls();
  checkHealth();
  await refresh();
  setInterval(refresh, 6000);
  setInterval(checkHealth, 10000);
});
