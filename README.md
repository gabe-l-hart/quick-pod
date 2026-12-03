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

## Architecture

```
cmd/podcast/main.go          entry point
internal/
  home/                      QUICK_POD_HOME resolution (platform dirs, env override)
  cli/                       orchestration (flags → pipeline → render → artifacts)
  config/                    one config file, env expansion, validation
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
