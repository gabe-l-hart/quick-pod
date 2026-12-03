// quick-pod web UI
const $ = (s, r=document) => r.querySelector(s);
const $$ = (s, r=document) => [...r.querySelectorAll(s)];

const state = {
  episodes: [],
  jobs: [],
  search: "",
  audioFilter: "all", // all | with | without
  sort: "newest",
  creating: null,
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
function toast(msg, kind="") {
  const wrap = $("#toast-wrap");
  const el = document.createElement("div");
  el.className = `toast ${kind}`;
  el.textContent = msg;
  wrap.appendChild(el);
  setTimeout(()=> el.remove(), 4000);
}

// Header health
async function checkHealth() {
  try {
    const h = await api.get("/api/health");
    $("#health-dot").classList.remove("offline");
    $("#health-text").textContent = `online · ${h.out_dir?.split("/").pop() || "ready"}`;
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
  const audio = ep.has_audio ? `
    <div class="ep-audio">
      <audio controls preload="none" src="/api/episodes/${encodeURIComponent(ep.episode_id)}/audio"></audio>
      <div class="ep-audio-links">
        <a href="/api/episodes/${encodeURIComponent(ep.episode_id)}/audio" target="_blank">direct</a>
        <a href="/api/episodes/${encodeURIComponent(ep.episode_id)}/stream" target="_blank">stream</a>
        <a href="/api/episodes/${encodeURIComponent(ep.episode_id)}/ws" title="ws://">ws</a>
        <span style="margin-left:auto;color:var(--text-faint)">${fmtDuration(ep.audio_seconds||ep.duration_sec)} · ${ep.word_count||"?"} words</span>
      </div>
    </div>` : `<div style="font-size:12px;color:var(--text-faint);padding:6px 0;">No audio yet — ${ep.dry_run ? "dry-run" : "awaiting render"}</div>`;

  return `<article class="ep-card" data-id="${esc(ep.episode_id)}">
    <div class="ep-topbar ${verdictClass}"></div>
    <div class="ep-body">
      <div class="ep-title" title="${esc(ep.topic||ep.episode_id)}">${esc(ep.topic||ep.episode_id)}</div>
      <div class="ep-id"><code>${esc(ep.episode_id)}</code> <span>· ${timeAgo(ep.generated_at)}</span></div>
      <div class="ep-meta">${badge} ${audioBadge} ${ep.iterations ? `<span class="badge">${ep.iterations} iters</span>` : ""}</div>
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
    // server-side search also applied; but we do client filtering for live typing
    // we still pass has_audio for efficiency when selected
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
  el.innerHTML = running.map(j=> `<div class="job-pill"><span class="job-status ${j.status}">${j.status}</span> <code>${esc(j.episode_id||j.id.slice(0,8))}</code> ${esc(j.topic?.slice(0,40)||"")}</div>`).join("");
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
  // also allow header button
  $("#new-btn").addEventListener("click", ()=>{
    body.classList.remove("hidden");
    toggle.querySelector(".chev").style.transform = "rotate(180deg)";
    $("#topic").focus();
    window.scrollTo({ top: 0, behavior: "smooth" });
  });

  // docs: add/remove
  $("#add-doc").addEventListener("click", addDocRow);
  function addDocRow(val="") {
    const row = document.createElement("div");
    row.className = "doc-row";
    row.innerHTML = `<input class="input" placeholder="arXiv ID, URL, or local path (e.g. 1706.03762) " value="${esc(val)}"><button type="button" class="btn btn-ghost btn-icon" title="Remove">×</button>`;
    row.querySelector("button").addEventListener("click", ()=> row.remove());
    $("#docs-list").appendChild(row);
  }
  // start with one empty
  addDocRow();

  $("#create-form").addEventListener("submit", async (e)=>{
    e.preventDefault();
    const topic = $("#topic").value.trim();
    if (!topic) { toast("Topic is required", "error"); $("#topic").focus(); return; }
    const docs = [...$("#docs-list").querySelectorAll("input")].map(i=>i.value.trim()).filter(Boolean);
    const payload = {
      topic,
      docs: docs.length ? docs : undefined,
      dry_run: $("#dry_run").checked || undefined,
      mock: $("#mock").checked || undefined,
      force: $("#force").checked || undefined,
      force_render: $("#force_render").checked || undefined,
      update_phase: $("#update_phase").value || undefined,
    };
    $("#create-btn").disabled = true;
    $("#create-btn").textContent = "Creating…";
    $("#create-hint").textContent = "";
    try {
      const { data } = await api.post("/api/episodes", payload);
      toast(`Queued ${data.episode_id}`, "success");
      // show job tracker
      startJobPoll(data.job_id, data.episode_id);
      // reset some fields
      $("#topic").value = "";
      $("#docs-list").innerHTML = ""; addDocRow();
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
      // keep button visible while user is scrolled up and new logs arrived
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
  // scroll to bottom initially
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
  // cancel prior
  if (pollTimer) clearTimeout(pollTimer);
  $("#job-close").onclick = () => { card.hidden = true; if(pollTimer) clearTimeout(pollTimer); };
  $("#job-view").onclick = async () => {
    await refresh();
    // close create panel to see catalog
  };
}

// Detail dialog
async function openDetail(id, initialTab="overview") {
  const dlg = $("#detail-dlg");
  $("#detail-title").textContent = "Loading…";
  $("#detail-sub").textContent = id;
  dlg.showModal();
  // set tabs
  setTab(initialTab);
  try {
    const detail = await api.get(`/api/episodes/${encodeURIComponent(id)}`);
    $("#detail-title").textContent = detail.topic || detail.episode_id;
    $("#detail-sub").textContent = `${detail.episode_id} · ${detail.prompt_hash} · ${detail.generated_at ? new Date(detail.generated_at).toLocaleString() : ""}`;
    renderDetail(detail);
  } catch (e) {
    $("#detail-title").textContent = "Error";
    $("#detail-panel-overview").innerHTML = `<div class="pre">${esc(String(e))}</div>`;
  }
}

function renderDetail(d) {
  // overview meta table
  const verdictPass = d.verdict_pass===true ? `<span class="badge pass">pass</span> ${esc(d.verdict||"")}` : d.verdict_pass===false ? `<span class="badge fail">fail</span> ${esc(d.verdict||"")}` : esc(d.verdict||"—");
  $("#detail-panel-overview").innerHTML = `
    <div class="meta-table">
      <div class="meta-row"><div class="meta-key">Episode ID</div><div class="meta-val"><code>${esc(d.episode_id)}</code></div></div>
      <div class="meta-row"><div class="meta-key">Slug</div><div class="meta-val">${esc(d.slug||"—")}</div></div>
      <div class="meta-row"><div class="meta-key">Prompt hash</div><div class="meta-val"><code>${esc(d.prompt_hash||"")}</code></div></div>
      <div class="meta-row"><div class="meta-key">Topic</div><div class="meta-val">${esc(d.topic||"")}</div></div>
      <div class="meta-row"><div class="meta-key">Verdict</div><div class="meta-val">${verdictPass}</div></div>
      <div class="meta-row"><div class="meta-key">Iterations</div><div class="meta-val">${esc(d.iterations??"—")}</div></div>
      <div class="meta-row"><div class="meta-key">Words / duration</div><div class="meta-val">${esc(d.word_count||"—")} words · ${fmtDuration(d.audio_seconds||d.duration_sec||0)} · ${esc(d.sources_count??0)} sources</div></div>
      <div class="meta-row"><div class="meta-key">Generated</div><div class="meta-val">${esc(d.generated_at||"—")}</div></div>
      <div class="meta-row"><div class="meta-key">Dir</div><div class="meta-val"><code>${esc(d.dir||"")}</code></div></div>
      <div class="meta-row"><div class="meta-key">Audio</div><div class="meta-val">${d.has_audio ? `has ${esc(d.audio_format)} · <a href="/api/episodes/${encodeURIComponent(d.episode_id)}/audio" target="_blank">download</a>` : "no audio (dry-run or not yet rendered)"}</div></div>
    </div>
    ${d.has_audio ? `<div style="margin-top:14px" class="ep-audio"><audio controls preload="none" src="/api/episodes/${encodeURIComponent(d.episode_id)}/audio" style="width:100%"></audio></div>` : ""}
    <details style="margin-top:12px"><summary style="cursor:pointer;font-weight:600">Raw meta.json</summary><pre class="pre json">${esc(JSON.stringify(d.meta, null, 2))}</pre></details>
  `;

  // script
  const scriptEl = $("#detail-panel-script");
  if (d.script) {
    // script is JSON (segments etc.)
    const md = d.script_md ? `<h4 style="margin:10px 0 6px">Markdown</h4><pre class="pre">${esc(d.script_md)}</pre>` : "";
    scriptEl.innerHTML = `<pre class="pre json">${esc(JSON.stringify(d.script, null, 2))}</pre>${md}`;
  } else if (d.script_md) {
    scriptEl.innerHTML = `<pre class="pre">${esc(d.script_md)}</pre>`;
  } else {
    scriptEl.innerHTML = `<div class="pre">No script yet.</div>`;
  }

  // research
  const researchEl = $("#detail-panel-research");
  if (d.research) {
    researchEl.innerHTML = `<pre class="pre json">${esc(JSON.stringify(d.research, null, 2))}</pre>` + (d.brief_text ? `<h4 style="margin:12px 0 6px">Brief (research.md)</h4><pre class="pre">${esc(d.brief_text)}</pre>` : "");
  } else if (d.brief_text) {
    researchEl.innerHTML = `<pre class="pre">${esc(d.brief_text)}</pre>`;
  } else {
    researchEl.innerHTML = `<div class="pre">No research yet.</div>`;
  }

  // critique
  const critEl = $("#detail-panel-critique");
  if (d.critique) {
    critEl.innerHTML = `<pre class="pre json">${esc(JSON.stringify(d.critique, null, 2))}</pre>`;
  } else {
    critEl.innerHTML = `<div class="pre">No critique yet.</div>`;
  }

  // iterations
  loadIterations(d.episode_id);

  // raw: keep meta already shown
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
        <pre class="pre json" style="max-height:220px">${esc(JSON.stringify(it, null, 2))}</pre>
      </div>`;
    }).join("");
  } catch (e) {
    el.innerHTML = `<div class="pre">Failed: ${esc(String(e))}</div>`;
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
    const rect = e.target.getBoundingClientRect();
    // close on backdrop click: if click is outside dialog's content box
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
  // keyboard shortcuts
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
  setInterval(refresh, 6000); // poll for new episodes / job completion
  setInterval(checkHealth, 10000);
});
