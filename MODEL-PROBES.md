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

## What this does *not* tell us

- Strict-schema vs loose output is a **format** choice, not a capability
  one — the words are roughly the same (~600–800 per call) either way.
- The segmented approach does not make the model *write* better; it gives
  the model multiple opportunities. The 4-body-segment plan is a heuristic
  sized for this model, not a universal constant.
- A run that shows `verdict: FAIL` with a script near the gate (e.g. 2510 of
  2550) is the honest behavior of the gate — not a bug in the pipeline.
