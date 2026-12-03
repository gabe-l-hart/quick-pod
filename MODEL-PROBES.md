# Probing the model's capacity to produce long scripts

This document records how we investigated a simple-looking question:
**is the script coming out too short because of the output token limit,
or is it a model behavior limitation?**

Bottom line up front: **the token limit is not the bottleneck.** At
`max_tokens: 8192` and at `max_tokens: 16384`, the model stops with
`finish_reason: stop` — it chooses to stop — rather than being truncated
(`finish_reason: length`). It writes only ~500–800 words of segment text
per call, regardless of the limit. That is why the writer now generates
per-segment instead of one long call.

---

## Environment

- Endpoint: `http://100.64.0.1:9797/v1` (OpenAI-compatible, llama.cpp)
- Model: `ibm-granite/granite-switch-4.1-8b-GGUF:Q4_K_M`
- Pipeline budget: 17 minutes × 150 wpm = **~2550 words**
- Default `max_tokens` in this repo: **8192** (`internal/config/config.go`)
- Temperature: 0.7 (primary LLM)
- Config used for all runs: `./podcasts.yaml` (see below)

The same endpoint doubles as the critic and the systemone decision model
in `podcasts.yaml`. Nothing here requires GPU access — only the network
endpoint above.

## How to verify everything yourself

All commands below are copy-pasteable. The server must be reachable first:

```bash
curl -s http://100.64.0.1:9797/v1/models | python3 -m json.tool | head -20
```

---

## Experiment 1 — single-shot strict-schema call (the original failure mode)

This is the shape the pipeline originally used: one call asks for title +
summary + all segments as a single JSON object, with a strict JSON schema.

```bash
for MT in 16384 8192; do
curl -s -m 300 http://100.64.0.1:9797/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{
  "model": "ibm-granite/granite-switch-4.1-8b-GGUF:Q4_K_M",
  "messages": [
    {"role": "system", "content": "You are a podcast writer. Write an engaging, accurate spoken script for a 15-20 minute episode about the given topic. Rules: ground every fact in the research brief; natural spoken short sentences; no markdown; no stage directions; structure the episode as audio segments of kind intro, body, synthesis and outro (at least 3 body segments). Your output MUST be a JSON object matching the required schema, with: title, summary, segments: an ordered array of {kind, title, text, approx_sec}."},
    {"role": "user", "content": "Topic: IBM Z mainframe. Duration target: about 17 minutes (~2550 words, ~150 wpm). Research brief (only source of facts): z16 with Telum processor, z/OS integration, quantum-safe technologies, AI inferencing, capacity-on-demand. Write the script now. At least 3 body segments."}
  ],
  "max_tokens": '$MT',
  "temperature": 0.7,
  "response_format": {
    "type": "json_schema",
    "json_schema": {
      "name": "Script",
      "schema": {
        "type": "object",
        "properties": {
          "title": {"type": "string"},
          "summary": {"type": "string"},
          "segments": {"type": "array", "items": {"type": "object", "properties": {"kind": {"type": "string", "enum": ["intro","body","synthesis","outro"]}, "title": {"type": "string"}, "text": {"type": "string"}}, "required": ["kind","text"]}}
        },
        "required": ["title","segments"]
      }
    }
  }
}' > out/_mt_test.json
python3 -c "
import json
d = json.load(open('out/_mt_test.json'))
c = d['choices'][0]['message']['content']
print('max_tokens=', $MT, 'finish=', d['choices'][0].get('finish_reason'))
print('content words=', len(c.split()))
try:
    obj = json.loads(c)
    print('segment words=', sum(len(s.get('text','').split()) for s in obj.get('segments',[])), 'segments=', len(obj.get('segments',[])))
except Exception as e:
    print('parse error:', e, 'first 300:', c[:300])
"
done
```

**Observed result:**

| max_tokens | finish_reason | content words | segment words | segments |
|---|---|---|---|---|
| 16384      | stop          | 801           | 621               | 8        |
| 8192       | stop          | 625           | 482               | 6        |

Raising the limit from 8192 to 16384 bought only ~20% more words. It did **not**
change the mode — the model stops at ~500–800 words either way. The limit is
not the cause of the short scripts. (`finish=stop` in both cases; truncation
would be `finish=length`.)

A note on the earlier data: a plain-text (no JSON schema) completion of a full
episode reached ~2035 words at `max_tokens: 8192` in earlier probing. That path
is unusable for the pipeline because the output is not parseable as a structured
episode; it does not validate the strict-schema path.

## Experiment 2 — loose one-shot, no strict schema

Is the JSON schema itself what makes the model give up? Same episode, but the
writer is asked to reply with a JSON object as an instruction rather than a
strict `response_format`:

```bash
curl -s -m 300 http://100.64.0.1:9797/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{
  "model": "ibm-granite/granite-switch-4.1-8b-GGUF:Q4_K_M",
  "messages": [
    {"role": "system", "content": "You are a podcast writer. Write an engaging, accurate spoken script for a 15-20 minute episode about the given topic. Ground every fact in the research brief; sound natural; short sentences; no markdown; no stage directions. Structure: intro, at least 3 body segments, synthesis, outro."},
    {"role": "user", "content": "Topic: IBM Z mainframe. Duration target: about 17 minutes (~2550 words, ~150 wpm). Research brief (only source of facts): z16 with Telum processor, z/OS integration, quantum-safe technologies, AI inferencing, capacity-on-demand. Write the script now. Respond with a JSON object {\"title\": ..., \"summary\": ..., \"segments\": [{\"kind\": \"intro\", \"title\": \"...\", \"text\": \"...\"}]}."}
  ],
  "max_tokens": 16384,
  "temperature": 0.7
}' > out/_mt_test2.json
python3 -c "
import json
d = json.load(open('out/_mt_test2.json'))
c = d['choices'][0]['message']['content']
print('finish=', d['choices'][0].get('finish_reason'), 'content words=', len(c.split()))
try:
    obj = json.loads(c)
    total = sum(len(x.get('text','').split()) for x in obj.get('segments',[]))
    print('segment words=', total, 'segments=', len(obj.get('segments',[])))
    for x in obj.get('segments',[]): print(' ', x.get('kind'), len(x.get('text','').split()))
except Exception as e:
    print('parse error:', e, 'first 200:', c[:200])
"
```

**Observed result:** `finish=stop`, ~681 content words — still one long call,
still stops early. One nuance: the loose completion wrapped the JSON in
```` ```json ```` fences, so the parse error you see if you `json.loads` it
directly is a *test-harness* issue (this probe did not strip the fences). The
meaningful number is the word count: ~680, not ~2550, `finish=stop`.

**Note on the parse-failure flag:** it is not that the model cannot emit JSON —
the strict-schema path emits valid JSON reliably. The model simply does not
sustain ~2500 words in one pass.

## Experiment 3 — per-segment probe (the writer's actual pattern)

Writers are written one call per segment with an explicit per-segment budget.
Probe one 500-word body segment:

```bash
curl -s -m 300 http://100.64.0.1:9797/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{
  "model": "ibm-granite/granite-switch-4.1-8b-GGUF:Q4_K_M",
  "messages": [
    {"role": "system", "content": "You are a podcast writer. Write ONE segment of a 15-20 minute spoken-word podcast episode about the given topic. Rules: ground every fact in the brief; natural spoken style; no markdown; write approximately the word count given; do not stop early."},
    {"role": "user", "content": "Topic: IBM Z mainframe — operating system primitives on a mainframe vs Linux. Research brief: Z provides UNIX Services, zLinux, high-throughput networking, LPARs, zero-downtime upgrades. Segment to write: body (2 of 4). Target: ~450 words of spoken text. Write the body segment now. Respond with JSON {\"kind\": \"body\", \"title\": \"...\", \"text\": \"...\"}"}
  ],
  "max_tokens": 4096,
  "temperature": 0.7
}' | python3 -c "
import sys, json
d = json.load(sys.stdin)
c = d['choices'][0]['message']['content']
print('finish=', d['choices'][0].get('finish_reason'), 'words=', len(c.split()))
"
```

**Observed result:** `finish=stop`, ~422 words for a ~450-word target
(~94% of target).

This is the shape the whole writer now uses — one call per segment, explicit
budget per call, one re-write when a segment lands under 75% of its budget.

## Experiment 4 — the full pipeline, dry-run

```bash
go build -o quick-pod ./cmd/podcast
timeout 900 ./quick-pod -config ./podcasts.yaml -topic "IBM Z mainframe" -dry-run -verbose
```

**Observed result (final iteration of the segmented writer):**

```
iteration 1/4: script ready (2133 words)   critique=0.72
iteration 2/4: script ready (2026 words)   critique=0.78
iteration 3/4: script ready (2326 words)   critique=0.78
iteration 4/4: script ready (1933 words)   critique=0.88
verdict: FAIL (systemone, weighted=0.714 (threshold=0.50); script is 1933 words (< minimum 2550))
```

Per-segment breakdown for iteration 4:

```bash
python3 - <<'EOF'
import json
d = json.load(open('out/ibm-z-mainframe/iterations/iteration-4.json'))
for seg in d['script']['segments']:
    print(f"{seg['kind']:10} {len(seg['text'].split()):5} words  title={seg['title'][:60]}")
print('TOTAL', sum(len(s['text'].split()) for s in d['script']['segments']))
EOF
```

**Observed result:**

```
intro        208
body         357
body         402
body         220   <- fell to 48% of its 459-word target despite the retry
body         352
synthesis    160
outro        234
TOTAL       1933 of 2550 (76%)
```

The gate in `internal/pipeline/loop.go` is deterministic and does not care
about the score: a script under `pipeline.min_words` (default = full word
budget) is forced `Pass=false` with "SCRIPT TOO SHORT" injected as the first
issue. So the pipeline fails honestly — it does **not** invent a pass.

## How to reproduce the segment-per-call writer on your own model

If your model handles long outputs better (e.g. a larger 8B+/70B model),
the same pipeline should work: rebuild and rerun

```bash
go build -o quick-pod ./cmd/podcast
timeout 900 ./quick-pod -config ./podcasts.yaml -topic "IBM Z mainframe" -dry-run -verbose
```

and check the printed `script ready (N words)` lines — those are the full
word count of the stitched script. If a pass is reachable with your model,
the per-segment split and the gate remain valid; if not, consider
`pipeline.min_words` (e.g. `2550` or `-1` to disable) in `podcasts.yaml` —
the gate is an explicit knob, not a hidden default.


## Experiment 5 — story-topic probes: constrained decoding vs. markdown

Topic used throughout: **The Night the Lighthouse Keeper Fell Asleep** — a story
podcast, no facts or research required (per reviewer feedback: earlier probes
required the model to write long content without enough context, so the right
behavior was refusing to hallucinate).

### (a) title field removed — strict schema, one-shot

Strict JSON schema with `title` removed from the segment object
(`{kind, text}` only). Same story topic, same one-shot shape:

```bash
curl -s -m 550 http://100.64.0.1:9797/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{ "model": "ibm-granite/granite-switch-4.1-8b-GGUF:Q4_K_M",
        "messages": [ {"role":"system","content":"You are a podcast writer. ..."},
                      {"role":"user","content":"Topic: The Night the Lighthouse Keeper Fell Asleep. ... Duration target: about 15 minutes."} ],
        "max_tokens": 16384, "temperature": 0.7,
        "response_format": {"type":"json_schema","json_schema":{"name":"Episode","schema":{"type":"object","properties":{"summary":{"type":"string"},"segments":{"type":"array","items":{"type":"object","properties":{"kind":{"type":"string","enum":["intro","body","synthesis","outro"]},"text":{"type":"string"}},"required":["kind","text"]}}}},"required":["summary","segments"]}}}}'
```

**Observed:** `finish=stop`, 412 segment words (vs. 249 baseline with the title kept).

### (b) no constrained decoding — markdown output, one-shot

No `response_format`. Markdown instructions: `# title`, `## Intro / ## Body 1..N / ## Synthesis / ## Outro`, spoken text under each heading.

**Observed:** `finish=stop`, **532 words** (6 segments, ~89 words/segment).

### (c) inflated requested length — markdown, `~4000 words` target

Same markdown shape, target ~27 minutes (~4000 words), "write as many words as you can":

**Observed:** `finish=stop`, **871 words** (about half the requested length).
The response ended with "(End of episode.)" — the model self-terminated rather
than continuing, even at an inflated target.

### (a) per-segment — strict schema, no title, ~400-word target

```bash
curl -s ... -d '{"model":"ibm-granite/granite-switch-4.1-8b-GGUF:Q4_K_M",
  "messages":[{"role":"system","content":"You are a podcast writer. Write ONE segment ... Your output MUST be a JSON object ... with: kind, text."},
              {"role":"user","content":"Topic: The Night the Lighthouse Keeper Fell Asleep ... Segment to write: body (2 of 4). Target: ~400 words of spoken text."}],
  "max_tokens":4096,"temperature":0.7,
  "response_format":{"type":"json_schema","json_schema":{"name":"Segment","schema":{"type":"object","properties":{"kind":{"type":"string","enum":["intro","body","synthesis","outro"]},"text":{"type":"string"}},"required":["kind","text"]}}}}'
```

**Observed:** `finish=stop`, **310 text words** (78% of the ~400 target).

### (b) per-segment — markdown, no schema, ~400-word target

Same prompt but plain text, no `response_format`:

**Observed:** `finish=stop`, **398 words** (99.5% of the target).

### (b) per-segment — markdown, no schema, ~600-word target

Same shape, target ~600 words:

**Observed:** `finish=stop`, **663 words** (~111% of the target).

### Summary table

| probe | format | target | words | finish |
|---|---|---|---|---|
| baseline one-shot | strict JSON | ~2550 | 249 | stop |
| (a) one-shot, no title | strict JSON | ~2550 | 412 | stop |
| (b) one-shot | markdown | ~2550 | 532 | stop |
| (c) one-shot, inflated (~4000) | markdown | ~4000 | 871 | stop |
| (a) per-segment | strict JSON, no title | ~400 | 310 | stop |
| (b) per-segment | markdown | ~400 | 398 | stop |
| (b) per-segment | markdown | ~600 | 663 | stop |

**Findings:**

1. Constrained decoding (strict `json_schema`) is a real handicap for this
   model. One-shot, removing the title field gains ~65%; per-segment, markdown
   gains ~28% in one call and reaches ~100–110% of the target (strict reached
   only ~78%).
2. Inflating the requested length does not unlock more output beyond ~870
   words in a single call — the model self-terminates regardless. Stamina,
   not the token budget.
3. The meta/summary field is where the model writes relative more, while
   segment text is thin — in the raw strict-schema baseline, the summary ran
   36 words while the smallest segment texts ran 28–47, and titles were only
   3–4 words. Removing the title field was still the single biggest
   strict-schema win.
4. If the pipeline keeps the per-segment writer, dropping `response_format`
   (and the `title` field) and letting the writer parse plain markdown
   segments is the concrete change this evidence points to.


## Experiment 6 — realistic probe: real grounding from the IBM Z run

This probe uses the REAL research output from the last `ibm-z-mainframe`
run (`out/ibm-z-mainframe/research.md`). To reconstruct exactly what the
writer receives, the actual summarize step was re-run on the raw brief
(the raw brief includes an irrelevant arXiv single-photon LiDAR paper as
source [7] — the summarizer condensed it away). The real summary, ~180
words, is what the writer sees in a real run:

> IBM Z mainframe servers, particularly the z16 launched in 2022 with the
> Telum processor, deliver secure, reliable, and high-performance transaction
> processing essential for modern digital transformation. The z/OS operating
> system, known for its scalability and security, underpins mission-critical
> workloads, supporting continuous availability for decades-old applications.
> The architecture incorporates enhancements like capacity-on-demand and
> hybrid-cloud connectivity, positioning IBM Z as a cornerstone for industries
> such as finance and government. A notable podcast moment could feature the
> z16's Telum processor integrating AI capabilities for real-time transaction
> analysis, a deep dive into z/OS's role in mission-critical operations, a
> case study of a financial institution's migration to IBM Z for improved
> throughput and security, and insights from an IBM architect on the benefits
> of capacity-on-demand for scalable computing resources. [1][2]

Real grounding does NOT unlock more output — the per-call stamina limit
still binds:

| probe | format | target | words |
|---|---|---|---|
| per-segment | markdown | ~460 | 383 (83%) |
| per-segment | markdown | ~600 | 495 (82%) |
| one-shot | markdown | ~2550 | ~480 spoken (19%) |
| one-shot (story topic, earlier) | markdown | ~2550 | 532 |

**Control (same probe, NO grounding — brief replaced by "none provided"):**
per-segment markdown produced **367 words** — essentially the same length,
but with hallucinated features ("LinuxONE", "Cryptographic Coprocessor",
"Secure Service Container", GDPR/HIPAA compliance) that are NOT in the
brief. Real grounding buys **quality**, not length.

**Implication for the writer:** real grounding alone cannot make this
8B model hit ~2550 words in a single call — per-call stamina (~380–500
words) is the binding constraint. The per-segment markdown shape is
therefore required, and the plan should reach the gate with MORE segments
(e.g. 5–6 body segments at ~420-word targets ≈ 2100 + intro/synth/outro
≈ 2600 total) rather than 4 larger ones. A plain-markdown segment writer
(no `response_format`, no `title` field, no JSON parsing) is the single
biggest lever this data supports.

**Research-pipeline bug worth flagging:** the raw `research.md` lists an
irrelevant arXiv paper (Single-photon LiDAR, 2103.05860) as source [7] —
the trusted-arXiv source pulled a paper that matches nothing about IBM Z.
The summarizer condensed it away in this particular run, but the raw
brief is wrong; the research agent's trusted-source handling should be
looked at.


## Experiment 7 — full raw research vs. the ~180-word summary

Hypothesis (reviewer): the writer receives only ~180 words of summary, so
that may be capping the depth of the script. Test: give the writer the
FULL raw `research.md` (~30KB) instead of the summary — the model supports
128k context, so the brief is nowhere near the context limit.

### Per-segment, markdown, IBM Z topic, ~460-word target

| grounding | words |
|---|---|
| ~180-word summary (real run) | 383 |
| cleaned brief (~2.1KB, IBM Z sections only, no arXiv junk) | 407 |
| FULL raw `research.md` as-is (~30KB, incl. the irrelevant arXiv paper) | 375 |

### One-shot, markdown, ~2550-word target

| grounding | spoken words |
|---|---|
| ~180-word summary | ~480 |
| FULL raw `research.md` as-is (~30KB) | ~418 |

### Finding

**More context does NOT unlock more output.** The model produces ~380–480
spoken words per call regardless of whether the grounding is ~180 words
(summary), ~2KB (clean section), or ~30KB (full raw, including ~28KB of
irrelevant arXiv junk). The 8B granite model's per-call output ceiling
(~400–500 words) is model stamina, not context. The summary is NOT what is
capping the script length.

Quality note: all three variants produced similar content (same facts used,
~same depth). Full raw even hallucinated a specific number ("throughput
increased by over 30%") not present in the brief — more context did not
mean more faithful output either.

**Conclusion for the writer:** keep the 180-word summary (it is not
limiting output), and treat the segment-count / format levers as the real
controls on length. Context is not a lever for this model.


## Experiment 8 — separating planning from generation

Two-step writer: (1) a planning call generates a markdown outline with
per-segment target word lengths; (2) each segment is then written as raw
markdown individually against its planned target, using the same per-segment
prompt shape as the earlier probes.

### Step 1 — planning call

Same summary, asked for an outline (title + one line per segment:
`- Body 1 | title | ~N words`). Result:

```
- Intro | Setting the Stage for IBM Z | ~100 words
- Body 1 | The z16 and Telum Processor Revolution | ~800 words
- Body 2 | Deep Dive into z/OS: Scalability and Security | ~900 words
- Body 3 | Migration Case Study: Financial Institution's Transition | ~650 words
- Synthesis | IBM Z's Role in Hybrid Cloud and Future Innovations | ~150 words
- Outro | The Enduring Legacy of IBM Z | ~50 words
```

The outline sum is ~2650 — but its per-segment targets (~800–900) are far
beyond what this model writes per call. Generating against it as-is:

| segment | target | actual |
|---|---|---|
| intro | 100 | 141 |
| body 1 | 800 | 494 |
| body 2 | 900 | 862 |
| body 3 | 650 | 521 |
| synthesis | 150 | 150 |
| outro | 50 | 102 |
| **total** | **2650** | **2270** |

### Step 2 — realistic outline (≤450-word segment targets, 5 body segments)

Re-planning with the same model but a hard constraint ("each segment ≤450
words; 5-6 body segments"):

```
- Intro | Setting the Stage for IBM Z | ~300 words
- Body 1 | The z16 and Telum Processor Launch | ~400 words
- Body 2 | Exploring z/OS: The Heart of IBM Z | ~400 words
- Body 3 | Migration Case Study: Financial Institution Success | ~400 words
- Body 4 | Capacity on Demand: IBM Architect Insights | ~400 words
- Body 5 | Industry Impact: Finance and Government Perspectives | ~400 words
- Synthesis | IBM Z's Role in Modern Enterprises | ~350 words
- Outro | The Future of IBM Z and Digital Transformation | ~200 words
```

Generating each segment as raw markdown against that plan:

| segment | target | actual |
|---|---|---|
| intro | 300 | 377 |
| body 1 | 400 | 492 |
| body 2 | 400 | 413 |
| body 3 | 400 | 451 |
| body 4 | 400 | 312 |
| body 5 | 400 | 357 |
| synthesis | 350 | 262 |
| outro | 200 | 167 |
| **total** | **2850** | **2831** |

### Findings

- **Planning + generation works:** 2831 words against a 2550 target —
  past the gate, in one pass, no retries.
- **The plan must be realistic.** An outline with ~800–900-word body targets
  produces 62% actual fill (the model cannot reliably exceed ~500 words per
  call); the realistic outline (≤450-word targets) produces 75–126% per
  segment. Planning is the mechanism that lets the model stay realistic.
- **Variance is real:** two 400-word body segments hit 492 and 312 in
  consecutive calls — keep the per-segment retry on short segments.
- **Hallucination persists:** the thin brief leaves the case-study gap empty
  and the model fills it with specific numbers ("30%", "40%") and named
  architects that are in no source. The plan does not fix grounding.
- **Harness noise:** in the prior-segments context, the model echoed the
  `[body] title — text` prefix into its own output. The writer's prior format
  should be unambiguous and put-and-away (e.g. "Previous sections covered
  (do not repeat)"), or drop snippets entirely.


## Result — implemented

The plan-then-generate shape is now the pipeline's writer (see
`internal/pipeline/writer.go`): a small **strict-JSON planning call**
(`script.plan.system` / `script.plan.user`, schema `EpisodePlan`) produces
the outline (title, summary, segments with kind/title/words), and each
segment is written as **raw markdown** (`script.segment.system` /
`script.segment.user`, no `response_format`) against its target, with one
re-write if a segment lands under 80% of target. The outline plans ~12%
over the word budget so the writer's ~85% fill rate clears the gate. The old
JSON-segment meta path (`script.meta.*`) is removed; the meta call folded into
the planner.

Pipeline runs on this shape (IBM Z mainframe, 2550-word budget):

| run | iterations | words | verdict |
|---|---|---|---|
| run-5 (first real run) | 1 | 2551 | PASS |
| run-6 | 1 | 2866 | PASS |

The deterministic fallback outline still exists (intro+synthesis+outro,
enough body segments at ≤450 each to clear the budget) and is used whenever
the planner call or parse fails.

Caveats still open: (1) the critique path (`json_schema`, same granite 8B)
still occasionally fills per-criterion scores with 0.00s (score still ~0.88);
(2) research output is variable run-to-run (API-fication vs System/360
topics) — content quality is dominated by the research agent, not the writer;
(3) stale iteration artifacts from failed runs are now cleaned by the
artifacts writer.

## What this does *not* tell us

- Strict-schema vs loose output is a **format** choice, not a capability
  one — the words are roughly the same (~600–800 per call) either way.
- The segmented approach does not make the model *write* better; it gives
  the model multiple opportunities. The 4-body-segment plan is a heuristic
  sized for this model, not a universal constant.
- A run that shows `verdict: FAIL` with a script near the gate (e.g. 2510 of
  2550) is the honest behavior of the gate — not a bug in the pipeline.
