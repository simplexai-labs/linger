# Local Inference

**From the agent to its memory, every layer lives on your machine.**

![Agents, runtimes, gateway, models and assets: the whole stack on one machine](../assets/feature-local-stack.jpg)

Pi can use a model managed on this computer or connect to your own API
endpoint. You can also use a subscription through the provider's runtime.
Your wiki, memory, sessions and files stay on your disk.

Antigravity uses the provider configured in its own CLI through ACP.
See [Antigravity setup](../apps/computer/README.md#antigravity).

How agents, approvals and background work share a model is in
[Model scheduling](model-scheduling.md).

## Model source

Choose a model source in Desktop setup. Selecting **Local model** starts
the device check. The other two options work without installing Python
or Linger Model Runtime.

![Desktop setup with Subscription selected](local-inference/desktop-setup.png)

| Source       | Runtime                           | Where the model runs                               |
| ------------ | --------------------------------- | -------------------------------------------------- |
| Local model  | Pi                                | This computer, managed by Linger Model Runtime     |
| Subscription | Claude Code, Codex or Antigravity | Your signed-in provider's service                  |
| BYOK         | Pi                                | A provider or a model server you run at an API URL |
| Self-hosted  | Pi                                | A model server you run, connected in Settings      |

The computer owner can add a local model later in **Settings › Models › Local
model**. Choose **Set up local models** to activate an installed Linger
Model Runtime or download the signed tools. Setup continues on the computer if
the web app reconnects.
Opening this page alone never starts the download.

![The owner can start local model setup from Settings](local-inference/web-models.png)

Settings lets you switch to Local model or BYOK. If an agent is working,
confirm before ending that work. Saving a BYOK endpoint leaves loaded local
models available. Switching to a local model keeps your saved endpoint.

For BYOK, enter the API URL and key. Linger supports OpenAI Chat Completions,
OpenAI Responses and Anthropic Messages. Refresh to list models or type the
model ID. Choose **Test** to check the endpoint. The computer stores your
key in a private file.

### Reuse a running local model server

The **Local model** setup option checks which models Linger can manage on
this computer. If setup says "No local model fits this computer" and you
already run an OpenAI-compatible server such as PolyStrata, choose **BYOK**
to connect to it.

1. Keep the model server running on the computer where the Agent runs. Copy
   the model ID from the server. If it exposes `GET /v1/models`, use the `id`
   of the model you want from the `data` list.
2. In desktop setup, select **BYOK**. In **Base URL**, enter the chat
   completions URL, for example `http://127.0.0.1:8081/v1/chat/completions`.
   Use your server's port and path. Enter its **Model ID** and, if your
   loopback HTTP server requires one, its **API key**.
3. Click **Install**. Setup sends a test request to that model before
   continuing.

On an existing installation, open **Settings › Models › BYOK**. If no
endpoint is saved yet, enter the same details and click **Test**. If an
endpoint is already saved, the panel opens on a summary card instead of the
form: click **Edit** to change it (the web app labels these fields **API URL**
and **Model**), then **Test** and **Save**. **Test** on the card re-tests the
saved endpoint. Choose **Save & Switch to BYOK** to use the endpoint, or
**Save** if BYOK is already active.

## Web search

On Subscription, Claude Code and Codex keep their own web search, and agents
are told to use it first and `teamhub web search` and `teamhub web open` when it
fails. On Local model and BYOK, Pi uses `teamhub web search` and
`teamhub web open` for search and page access. A Claude Code
or Codex that reaches its model through an API endpoint set up in its own
configuration keeps its web tools, but agents are told to use the `teamhub web`
commands instead, since those tools may not work through that API. The
commands use the web search providers set up on the server (Tavily, Brave
Search, Firecrawl, Exa or You.com).
Without any key they search DuckDuckGo, which is free but blocks searches that
come too often; You.com also works without a key, with lower quality. Pages are
read from this computer by default. When a provider needs a key, a card in the
chat asks for it.

## Background Memory and Wiki

Memory facts and reports, Agent Memory, and personal Wiki generation use the
Runtime on the Computer where the relevant Agent is placed. On Pi, these calls
require a Computer Daemon at 0.55.0 or later and run on the same model as
Pi's own work: its default model, whether that is a local model or your own
endpoint and key. Under Local model, downloaded is not loaded; load the model
from setup or **Settings › Models**. Background Pi calls run without tools or
a saved Pi session. If Pi or its model is unavailable, they wait or fail with
a Runtime error; they never switch to Codex or Claude Code.

On Daemon 0.67.0 or later, an Antigravity placement uses its ready Antigravity
Runtime for tool-free background calls. Agent Memory can also read Antigravity
session history starting with that Daemon version. On older Daemons or when
Antigravity is unavailable, background calls look for Claude Code and then
Codex on the same Computer and use the first ready Runtime.

A Codex or Claude Code placement can still use the other ready Runtime on
that Computer. A fallback uses the selected Runtime's default model. A remote
model endpoint receives the input needed for the task.

## Planning

The planner chooses hardware and model settings together: layer by layer, the
machine's platform, free memory and bandwidth narrow the catalog until one model,
quantization, context window and KV precision remain, and the smaller models are
packed around it.

![The same five layers on an RTX 4090 PC and a 32 GB Mac: the catalog keeps the models each platform supports, free memory sets the language model's share, only models whose weights and shared 128K KV pool fit go on, quality beats speed, and the decision and helper models are packed into what is left, so the Mac ends up with a smaller quantization and no MTP](../assets/feature-local-pick.jpg)

<!-- BEGIN GENERATED: public-tiers tiers, from llm-inference-lab docs/public-tiers.json; run scripts/public_tiers_sync.py there, do not edit here -->

| Machine                    | Model          | Quant                                             | Context | Decode, tok/s                                                                | SimplexAI | Compares with       |
| -------------------------- | -------------- | ------------------------------------------------- | ------- | ---------------------------------------------------------------------------- | --------- | ------------------- |
| Mac 16 GB                  | Qwen4-35B-A3B  | GSQ-RCO IQ3_XXS                                   | 24K     | 25.7 short chat median; 28.7 multi-turn agent; 25.6 for 2 concurrent clients | 51.8      | ≈ Claude Sonnet 4.6 |
| Mac 24 GB                  | Qwen4-35B-A3B  | GSQ-RCO IQ3_S                                     | 32K     | ~40 (est.)                                                                   | 51.8      | ≈ Claude Sonnet 4.6 |
| Mac 32 GB                  | Inkling 2 Mini | Unsloth Dynamic 3.0 UD-Q4_K_M                     | 32K     | ~30 (est.)                                                                   | 53.1      | ≈ Claude Sonnet 4.6 |
| Linux NVIDIA 8 GB + 32 GB  | Inkling 2 Mini | ISTA-DASLab GSQ-RCO IQ3_S                         | 32K     | ~60 (est.)                                                                   | 50.9      | ≈ Claude Opus 4.5   |
| Linux NVIDIA 12 GB + 32 GB | Inkling 2 Mini | ISTA-DASLab GSQ-RCO IQ3_S                         | 32K     | ~80 (est.)                                                                   | 50.9      | ≈ Claude Opus 4.5   |
| Linux NVIDIA 24 GB + 64 GB | Inkling 2 Mini | Unsloth Dynamic 3.0 UD-Q4_K_XL (Mainline_Support) | 128K    | 114.73 median, 136.79 at 1K, 132.66 at 8K, 118.93 at 32K, 92.81 at 120K      | 53.1      | ≈ Claude Sonnet 4.6 |

Decode speeds for physical-hardware tiers were measured in our lab; entries marked (est.) are reference estimates anchored to physical consumer devices and will be replaced as dedicated tier hardware is benchmarked. SimplexAI scores sit on the third-party AIHOT scale, where 50 is the reference average, and scores within 3 points count as the same level.

Test conditions and reference basis:

- Mac 16 GB (measured): Physical Apple M4 Mac mini with 16 GiB unified memory (active cooling); PolyStrata Metal BasinKV (pre-release d7c763e40, 32K x 2, text-only --vision off, 0 swapouts, 6.65 GiB peak wired). Shipped v0.2.1 uses PolyStrata v0.2.20-poly.14-rc.1 at 24K x 2 (24.5 tok/s physical M4 16 GB E2E); dedicated Metal BasinKV quality gate passed (MAC16G24GBASINKVV021: Linger 25 low 96.67% GO, TOOL_JSON_BROKEN=0, NIAH 4K–20K 100%).
- Mac 24 GB (estimate): Conservative estimate anchored to physical Apple M6 24 GB E2E on shipped v0.2.1 PolyStrata v0.2.20-poly.14-rc.1 32K x 2 (40.4–45.9 tok/s, 13.88 GiB peak wired) and retained physical M3/M6 24 GB IQ3_XXS benchmarks (32.7–58.4 tok/s); pending formal physical 24 GB IQ3_S benchmark archival.
- Mac 32 GB (estimate): Bandwidth-scaled estimate for typical 32–36 GB Apple Silicon Pro Macs (273–307 GB/s), anchored to our physical M6 24 GB UD-IQ3_XXS measurement (29.12 tok/s) and accounting for UD-Q4_K_M's larger active weights (~25 tok/s on base M6 32 GB); pending direct 32 GB Mac benchmarks.
- Linux NVIDIA 8 GB + 32 GB (estimate): Conservative scaling estimate from INK2IQ3AG (+22%–43% faster than UD-Q3_K_XL on the same 8 GB stand-in) anchored to PolyStrata's physical RTX 4070 Laptop 8 GB UD-Q3_K_XL run (~48–50 tok/s); pending direct physical 8 GB Linux benchmarks.
- Linux NVIDIA 12 GB + 32 GB (estimate): Conservative estimate from higher VRAM expert residency in INK2GSQ16P9 (2,700 vs 1,977 of 3,072 experts) anchored to PolyStrata community RTX 3060 12 GB UD-Q3_K_XL measurements (~68 tok/s); pending direct physical 12 GB Linux benchmarks.
- Linux NVIDIA 24 GB + 64 GB (measured): Dedicated RTX 4090 D 24 GB, PolyStrata v0.2.20-poly.11, 128K × 2 with GPU vision. Single-stream median across six prompt lengths from 1K to 120K. The test disabled --vram-pool, which Linux enables by default..

<!-- END GENERATED: public-tiers tiers -->

The table lists one configuration per tier, with physical-device decode speeds where
measured and physical-reference estimates where marked `(est.)`. For the plan setup
makes on every Mac and NVIDIA tier, on Windows as well as Linux, and the smaller
model it picks when memory is busy, see
[Hardware compatibility](https://docs.heylinger.com/hardware/compatibility).

Once the plan is approved, each model counts as installed only after it answers a real question.

## Inference engines

Local inference runs on [PolyStrata](https://github.com/simplexai-labs/PolyStrata)
and `llama.cpp`. Each token of a mixture-of-experts model uses only a few of its
experts, so PolyStrata keeps the most-used ones next to the GPU and leaves the
rest one level further away, in system RAM on a PC or on the SSD when unified
memory runs short on a Mac. Linger pairs PolyStrata with `llama.cpp` for 32 GB+
Apple silicon defaults, 48–96 GB NVIDIA GPUs, and dense GGUF models.

[BasinKV](https://github.com/simplexai-labs/PolyStrata/blob/main/docs/BASINKV.md)
in PolyStrata adds sparse long-context KV offload: a fixed hot slab stays in GPU
or unified memory while older KV blocks stream on demand from host memory,
keeping long contexts within consumer 8–24 GB GPUs and 16–24 GB Apple silicon
Macs. PolyStrata also provides native
[Qwen4-35B-A3B](https://github.com/simplexai-labs/PolyStrata/blob/main/docs/models/qwen4.md)
support across Windows/Linux CUDA and Apple silicon Metal, including native
vision (`mmproj-BF16`), embedded MTP speculative decoding, and `none`, `low`,
`high`, and `xhigh` reasoning effort levels.

![On an NVIDIA PC, CUDA memory holds the most-used experts and the CPU computes the rest from system RAM at the same time; on Apple Silicon, Metal unified memory holds the model when it fits and the SSD serves the rest, with the next layer read ahead; the model can also draft a few tokens that one full pass checks](../assets/feature-local-engine.jpg)

<sub>[PolyStrata](https://github.com/simplexai-labs/PolyStrata) is open source
(MIT) and runs alongside `llama.cpp` inside Linger Model Runtime.</sub>
