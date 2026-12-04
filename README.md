# quick-pod — research-driven podcast generator

A simple Go binary that turns a topic into a 15–20 minute podcast:

```
topic ──► research agent ──► script writer ──► critic ──► decision
              │                                   │
   arXiv / web search / docs / trusted URLs        │
              └────────────── loop until PASS ─────┘
                            │
                    ┌───────▼────────┐
                    │  TTS → audio.wav  │
                    └────────────────┘
```

The research stage is tool-calling and grounded in the configured sources
(general search, arXiv, trusted URLs, and any user-supplied documents). The
writer and the critic are **separate models** — the critic is an
**independently-configured LLM**, plus an optional **System One decision
endpoint** (TypeSafe Jev / llama.cpp `/v1/systemone`) for the pass/fail verdict.

## Build

```
go build -o quick-pod ./cmd/podcast
```

No external services are required to build or test. Tests run offline
(`httptest` mocks + golden files), and there is an offline dev mode:

```
./quick-pod --topic "..." --mock      # deterministic mock LLM, no network
```

## Quick start

```
# 1. copy and fill in the example config
cp examples/podcasts.yaml podcasts.yaml
#    (edit llm/critic base_url, model, keys; see examples/podcasts.yaml)

# 2. export env-var keys or edit the file
export LLM_API_KEY=...

# 3. run
./quick-pod --topic "retrieval-augmented generation" \
  --docs ../papers/attention.pdf \
  --docs 1706.03762

# 4. stop before audio (no TTS spend)
./quick-pod --topic "..." --dry-run

# 5. offline dev run (no config needed)
./quick-pod --topic "..." --mock
```

## How it works

1. **Topic** — `--topic` (required) or interactive prompt.
2. **Documents** — `--docs` (repeatable): local `.pdf/.txt/.md/.html`, URLs,
   and arXiv IDs (`1706.03762`, `https://arxiv.org/abs/1706.03762`).
   Converted to normalized text; failures are logged and skipped.
3. **Research** — a bounded tool-calling loop (max ~8 steps): `web_search`,
   `arxiv_search` (keyless), `fetch_url` (trusted URLs only), `read_document`.
   Produces a cited Markdown brief.
4. **Summarize** — the brief is condensed for the writer.
5. **Plan & Write** — the writer first produces a markdown outline (title,
   per-segment word targets ≤450 words, ≥3 body segments). The judge (the
   independent critic LLM — or the systemone decision model when
   `decision: "systemone"` is configured — then reviews the plan for
   duplication between segments — segment scope, overlap, redundant bodies —
   and if duplication is found the plan is re-planned once with the judge's
   issues as feedback (advisory: a check failure or an unparseable verdict
   never blocks the pipeline). Note the systemone path reports the
   duplication verdict without concrete per-segment issues, so the re-plan
   feedback in that case is a generic reminder to give each segment a
   distinct job. Each segment is then written as raw markdown against its planned
   target, with the earlier sections in context (the immediately previous
   section in full, earlier sections as short excerpts) so the writer can flow
   from where the last section left off. Each segment lands near its target or
   is re-written once with deficit feedback. No JSON schema is enforced at any
   step beyond the plan and the critic — the granite 8B degrades under
   constrained decoding, so the writer stays out of that path entirely.
6. **Critique** — the independent critic scores fit/accuracy/coverage/length/
   engagement via **constrained decoding** (OpenAI `response_format` or llama.cpp
   top-level `json_schema`; optional raw GBNF grammar).
7. **Decision** — `decision: "llm"` (default): the pass/fail verdict comes from
   the constrained critique. Or `decision: "systemone"`: the critic produces the
   full evaluation, then the verdict comes from a TypeSafe Jev / llama.cpp
   `/v1/systemone` call — each criterion is judged independently as a 0-1
   score, the deterministic weighted average is computed in Go, and an optional
   programmatic check runs on top.
8. **Loop** — steps 4–7 repeat until the verdict is PASS or the iteration cap
   is hit; issues are fed back into the next write. A PASS is not enough on its
   own: the loop also enforces a deterministic minimum length
   (`pipeline.min_words`, default = the target word budget), so a short script
   is rejected and the deficit is fed back to the writer — both decision paths.
9. **Render** — script segments are chunked (≤500 chars by default — the local
   Qwen3-TTS model served by llama.cpp silently caps rendered audio at ~40s
   regardless of input size) and synthesized via `/v1/audio/speech`
   (cloud or local llama.cpp). Each chunk is checked against the expected
   speech duration; a truncated chunk is split and re-rendered at half size,
   recursively. The chunks are concatenated into one WAV.

### Voices

The configured model (`ggml-org/Qwen3-TTS-12Hz-1.7B-Base-GGUF:Q4_K_M`) is the
**voice-cloning** variant of Qwen3-TTS. It has **no predefined voices** — the
`voice` field is accepted by the endpoint but ignored, and without a reference
clip every chunk is rendered with a differently-seeded random speaker (the
awkward per-chunk voice swap). The fix is to pin one voice across the episode:

```yaml
tts:
  speaker_ref: "assets/tts-reference.wav"          # short clip (<=30s)
  speaker_ref_text: "The words spoken in the reference clip."  # optional, ICL mode
```

The client base64-encodes the clip into `speaker_ref_b64` (plus
`speaker_ref_text` if set) on every request, so every chunk clones the same
voice. The repo ships a 3.6s reference clip in `assets/tts-reference.wav`
(generated once from the model — replace it with a clip of your own voice).

Per-episode voices are also possible without touching the config file:

- **CLI**: `podcast --topic "..." --voice ./my-voice.wav --voice-text "Hello world"`
- **REST API**: `POST /api/episodes` as `multipart/form-data` with `voice_sample` file
  + `voice_sample_text`, or as JSON with `voice_sample_b64` (base64 WAV) +
  `voice_sample_text`; `speaker_ref_b64`/`speaker_ref_text` are aliases
- **WebUI**: the "Voice sample" card lets you *Upload WAV/MP3* (≤30s, ≤10 MB) or
  *Record from mic* (browser `getUserMedia` → WAV encoder, 5–15s ideal, live
  level meter + waveform, preview playback), optional transcript, and a
  *Preview cloned voice* button that hits `POST /api/voice/preview` (which
  synthesizes a test phrase with your sample via the configured TTS). The
  chosen sample is copied to `voice-sample.wav` in the episode dir for
  provenance and served at `GET /api/episodes/{id}/voice`.

For a different voice model rather than a different clip in this variant: the
`Qwen3-TTS-12Hz-1.7B-CustomVoice` model ships 9 predefined voices (Vivian,
Serena, Uncle_Fu, Dylan, Eric, Ryan, Aiden, Ono_Anna, Sohee) selected by a
`voice` name; `VoiceDesign` designs a voice from a natural-language description;
`Base` (current) clones from a reference clip only. Kokoro-82M has 54 predefined
voices. Cloud providers (e.g. OpenAI `tts-1`) use their own named voice
catalogs.

Output (per episode, `<out-dir>/<episode-id>/`): `script.md`, `script.json`, `research.md`, `research.json`,
`critique.json`, `meta.json` (config snapshot, sources, failures, prompt hash),
`iterations/iteration-N.{md,json}`, and `audio.wav` if rendered
(after a PASS verdict, or with `--force-render`). The episode directory is named
`<slug-prefix>-<hash8>` where the hash is SHA-256 of the normalized prompt
(e.g. `retrieval-augmented-ge-1a2b3c4d`), so re-submitting the same prompt collides
on hash. Use `--force` to overwrite or `--update <phase>` (`research`, `script`, or
`render`) to refresh a single phase.

## Configuration

One file (`podcasts.yaml`, or `--config`). By default it lives in
`$QUICK_POD_HOME/podcasts.yaml`, where `$QUICK_POD_HOME` defaults to the
platform app data directory (`~/Library/Application Support/quick-pod` on macOS,
`~/.config/quick-pod` on Linux, `%AppData%\quick-pod` on Windows) and can be
overridden with the `QUICK_POD_HOME` env var. Legacy search also checks
`./podcasts.yaml` and `~/.config/podcasts/podcasts.yaml`. All prompts are
centralized in `internal/prompts/prompts.go` and can be overridden via the
`prompts:` section (priority: inline `overrides` > `files` > baked-in default).
See `examples/podcasts.yaml` for a fully-commented template and
`examples/prompts_example_note.md` for prompt details.

Config is validated at startup (missing keys, bad ranges, unreadable files).

### Home directory

`QUICK_POD_HOME` is the single root for persistent state:

```
$QUICK_POD_HOME/
  podcasts.yaml   # config (default location)
  out/            # episodes: <slug-prefix>-<hash8>/
  cache/          # optional cache
```

Override with `QUICK_POD_HOME=/tmp/my-home ./quick-pod --topic "..."`.
`--out` and `paths.output_dir` still work; they default to `$QUICK_POD_HOME/out`
when unset. Relative paths in config/flags are resolved from `cwd`; absolute
or `$QUICK_POD_HOME`-based paths are preferred for shared installs.

## Local llama.cpp

Tested design target — run three servers, then point `podcasts.yaml` at them:

```
llama-server -hf ggml-org/Qwen3-TTS-12Hz-1.7B-Base-GGUF -m model.gguf -c 8192   # TTS (/v1/audio/speech)
llama-server -hf ggml-org/OpenJev-GGUF -m model.gguf                              # decision model (/v1/systemone)
llama-server -hf ggml-org/my-model-GGUF -m model.gguf                              # primary + critic LLM (/v1/chat/completions)
```

`/v1/audio/speech` is OpenAI-compatible — the same client works for cloud and
local. Local TTS options (see PLAN.md §6.6): Pocket TTS (lightest, best on-device),
Kokoro-82M (natural, cheap CPU), Qwen3-TTS (highest quality, GPU-friendly),
Chatterbox. Do not run TTS on Termux/Android — use a LAN machine.

## REST server

The same binary can run as a REST backend, and a standalone `quick-pod-server`
binary is also built:

```
# either entry point works
./quick-pod --serve --addr :8080
./quick-pod-server --addr :8080 --config ./podcasts.yaml

# build both
make          # produces ./quick-pod and ./quick-pod-server
```

### Creating episodes

The POST body mirrors the CLI flags 1:1:

```bash
curl -X POST http://localhost:8080/api/episodes \
  -H 'Content-Type: application/json' \
  -d '{
    "topic": "quantum error correction",
    "docs": ["1706.03762", "https://example.com/paper.pdf"],
    "mock": true,
    "force": false,
    "dry_run": false,
    "force_render": false,
    "update_phase": ""
  }'
# → 202 Accepted
# {
#   "job_id": "47bd2cc...",
#   "episode_id": "quantum-error-co-1a2b3c4d",
#   "prompt_hash": "1a2b3c4d...",
#   "status": "pending"
# }
```

Fields map directly to CLI:

| JSON key       | CLI flag          | notes |
| -------------- | ----------------- | ----- |
| `topic`        | `--topic`         | required |
| `docs`         | `--docs` (repeat) | local paths, URLs, arXiv IDs |
| `dry_run`      | `--dry-run`       | skips TTS |
| `mock`         | `--mock`          | offline deterministic LLM |
| `force`        | `--force`         | overwrite existing episode with same hash |
| `force_render` | `--force-render`  | render audio even on FAIL |
| `update_phase` | `--update`        | `research` \| `script` \| `render` |

Creation is async: the handler queues a job, runs `cli.Run` in a goroutine,
and returns `202` with a `job_id`. Poll `GET /api/jobs/{id}` for progress and
logs. Conflict without `force`/`update_phase` returns `409`.

```bash
curl http://localhost:8080/api/jobs/$JOB_ID | jq
# { "id": ..., "status": "running"|"completed"|"failed", "logs": [...] }
```

### Listing & inspecting episodes

Episodes are stored on disk exactly as the CLI writes them
(`$QUICK_POD_HOME/out/<episode-id>/` with `meta.json`, `script.json`,
`research.json`, `critique.json`, `audio.wav`). The server scans that directory:

```bash
get /api/episodes                    # list, with ?search=&has_audio=&limit=&offset=
get /api/episodes/{id}               # detail: meta + script + research + critique
get /api/episodes/{id}/meta          # raw meta.json
get /api/episodes/{id}/script        # script.json (or markdown fallback)
get /api/episodes/{id}/research      # research.json / research.md
get /api/episodes/{id}/critique      # critique.json
get /api/episodes/{id}/iterations    # all iterations
get /api/episodes/{id}/iterations/1  # single iteration
delete /api/episodes/{id}            # remove from disk
```

```bash
curl http://localhost:8080/api/episodes | jq
curl http://localhost:8080/api/episodes/quantum-error-co-1a2b3c4d | jq
curl http://localhost:8080/api/episodes/quantum-error-co-1a2b3c4d/script | jq
```

### Playing audio — streaming endpoints

Three endpoints serve the same audio file; pick the one that fits the client:

#### 1. HTTP Range (recommended for browsers)

```
GET /api/episodes/{id}/audio
```

This is the primary playback endpoint. It serves the episode's
`audio.wav` (or `audio.mp3` etc.) via `http.ServeContent`, which handles
`Range: bytes=...`, `If-Modified-Since`, `ETag`, `206 Partial Content`,
and `HEAD` automatically. Point an `<audio>` tag at it:

```html
<audio controls src="/api/episodes/quantum-error-co-1a2b3c4d/audio"></audio>
```

Browsers use Range for seeking, preloading, and caching. It is the correct
choice for almost all playback. Example:

```bash
# full download
curl http://localhost:8080/api/episodes/$ID/audio -o episode.wav
# seek to 1 MiB offset
curl -H "Range: bytes=1048576-" http://localhost:8080/api/episodes/$ID/audio -o tail.wav
# HEAD for metadata
curl -I http://localhost:8080/api/episodes/$ID/audio
```

#### 2. Chunked streaming

```
GET /api/episodes/{id}/stream?chunk_size=32768&delay_ms=0
```

Sequential `Transfer-Encoding: chunked` with `Cache-Control: no-cache`.
Useful for `curl | mpv -` or for future live-generation where the file is
still being written. Each chunk is flushed immediately so playback can start
before the transfer completes.

#### 3. WebSocket

```
GET /api/episodes/{id}/ws        (Upgrade: websocket)
GET /api/episodes/{id}/audio/ws  (alias)
```

WebSocket is *not* needed for simple playback — HTTP Range is better — but
is provided for cases that need bidirectional control or that are behind
intermediaries blocking Range. The minimal RFC 6455 implementation (no
external deps) multiplexes binary and JSON frames:

- **Server → client:** binary frames = raw audio chunks; text frames = JSON
  control messages `{type: "hello"|"progress"|"done"|"error", ...}`.
- **Client → server:** text frames = JSON `{action: "play"|"pause"|"seek"|"stop", position?: number}`.

Non-WebSocket `GET` to the same path returns JSON usage info (`?info=1`).

Example with `websocat`:

```bash
websocat ws://localhost:8080/api/episodes/$ID/ws > episode.wav
# with offset seek
websocat "ws://localhost:8080/api/episodes/$ID/ws?offset=1048576" > tail.wav
```

Example browser JS:

```js
const ws = new WebSocket(`ws://localhost:8080/api/episodes/${id}/ws`);
ws.binaryType = 'arraybuffer';
ws.onmessage = (ev) => {
  if (typeof ev.data === 'string') {
    const msg = JSON.parse(ev.data);
    if (msg.type === 'hello') console.log('stream', msg);
  } else {
    // ev.data is ArrayBuffer with audio bytes
    audioBuffer.append(ev.data);
  }
};
// controls
ws.send(JSON.stringify({action: 'pause'}));
ws.send(JSON.stringify({action: 'seek', position: 1048576}));
```

For production, swapping the minimal upgrader for `gorilla/websocket` or
`coder/websocket` is a drop-in change — the wire protocol is unchanged.

### Web UI (optional, flag-gated)

An embedded single-page UI ships with the server — no build step, no external deps.
It shows a **catalog of all episodes** and a **create form** that POSTs to the same
`POST /api/episodes` the CLI uses.

Enable it with a flag or config:

```bash
./quick-pod --serve --web                # at http://localhost:8080/
./quick-pod-server --addr :9090 --web    # standalone server
```

```yaml
# podcasts.yaml
server:
  enable_web: true   # same as --web
```

When enabled, `GET /` serves the UI (`index.html` + `style.css` + `app.js` embedded
via `go:embed`); `GET /api` still returns the JSON API index, all `GET /api/*`
and `GET /health` remain unchanged. `GET /unknown` falls back to `index.html`
(SPA-style) so refresh on deep links works. `static_dir` takes precedence over
the embedded UI if both are set.

**What the UI does:**

* **Catalog** — grid of episode cards (topic, verdict badge, audio badge, word count,
  duration, iterations, date). Filters: text search (`topic`/`episode_id`/`slug`),
  `has_audio` toggle, sort (newest/oldest/words/duration). Auto-refreshes every 6s
  when jobs are running. Each card has an inline `<audio>` player wired to
  `GET /api/episodes/{id}/audio` (HTTP Range).
* **Create** — collapsible form mirroring CLI flags exactly: `topic` (required textarea),
  `docs` (repeatable inputs for URLs/arXiv IDs/paths), `mock`/`dry_run`/`force`/
  `force_render` toggles, `update_phase` select, **Voice sample** card (Default / Upload
  WAV-MP3 ≤30s / Record from mic with live level meter + waveform, 5–15s ideal,
  transcript input, *Preview cloned voice* via `POST /api/voice/preview`). Submit →
  `POST /api/episodes` as `multipart/form-data` when a voice file is present (otherwise
  JSON) → `202 {job_id}` → live-polls `GET /api/jobs/{id}` showing logs in a console
  pane. Conflict `409` is surfaced as “already exists — use force”. Voice uploads are
  stored as `voice-sample.wav` in the episode dir and served at
  `GET /api/episodes/{id}/voice`.
* **Detail** — click any card → modal with tabs: Overview (meta table + audio player),
  Script (`script.json` + `script.md`), Research (`research.json` + `research.md`),
  Critique, Iterations. Delete action calls `DELETE /api/episodes/{id}` with confirm.
* **Jobs + health** — header health dot from `GET /health`, stats bar (totals),
  running-jobs strip, toasts.

Screenshots live at runtime — run with `--web` and visit `http://localhost:8080/`.
A minimal standalone example stays in `examples/player.html`.

### Server config

`server:` in `podcasts.yaml` (see `examples/podcasts.yaml`):

```yaml
server:
  addr: ":8080"
  allow_cors: true
  read_timeout: "15s"
  write_timeout: "30s"
  enable_web: true       # serve embedded UI at / (also --web)
  static_dir: "./web"   # optional: serve static files at / (overrides enable_web)
```

All values are validated at startup.

### Choosing the right audio endpoint

| Use case | Recommended endpoint | why |
| -------- | -------------------- | --- |
| `<audio>` tag, native player, seek | `GET /audio` (Range) | browser-native, cached, seekable |
| CLI pipe, live tail | `GET /stream` | chunked, no Range needed |
| Bidirectional control, pause/seek over one connection, firewall that strips Range | `WS /ws` | full duplex, server can push while generating |

Unless you need WebSocket's duplex control, **use HTTP Range**.

## Architecture

```
cmd/podcast/main.go          entry point (CLI + --serve)
cmd/server/main.go           standalone REST server binary
internal/
  home/                      QUICK_POD_HOME resolution (platform dirs, env override)
  cli/                       orchestration (flags → pipeline → render → artifacts)
  config/                    one config file, env expansion, validation (incl. server:)
  episode/                   hash-based episode ID & conflict detection
  prompts/                   centralized, configurable prompts (baked-in defaults)
  llm/                       OpenAI-compatible chat client (retries, tool calling, constrained decoding)
  documents/                 pdf/html/arXiv/text converters (pure-Go, no cgo)
  search/                    arXiv (keyless) + Brave/Tavily/Serper
  research/                  tool-calling agent → cited brief
  pipeline/                  script writer, critic, iteration loop
  decision/                  System One decision model (Jev / llama.cpp)
  tts/                       /v1/audio/speech client + chunking
  audio/                     WAV parse/concat
  artifacts/                 script/research/critique/meta writers
  server/                    REST backend (episodes, jobs, audio Range/stream/WS)
  server/web/                embedded web UI (index.html + style.css + app.js, go:embed)
  mock/                      deterministic offline LLM (dev mode)
```

## Testing

```
go test ./...
```

All tests run offline. Golden fixtures (`testdata/fixture.pdf`), mock HTTP
servers for `llm`/`search`/`decision`, a mock LLM through the whole loop.

## Status / known limits

- MP3 assembly needs ffmpeg (WAV is the default, fully supported).
- The systemone adapter implements the confirmed `/v1/systemone` contract
  (`state` + `questions:{...}` → `answers:{...}`) — verified against the
  llama.cpp source; a live end-to-end test requires a decision model server.
- One narrator voice; the data model does not preclude host+guest later.
- Search provider contracts for Brave/Tavily/Serper are best-effort and should
  be re-checked against the current provider docs before enabling.
- Config gaps (real keys, endpoints, models, TTS voice) are intentionally
  left for the user — see `examples/podcasts.yaml`.
