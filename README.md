# PR #2094 UI Screenshots

Sanitized desktop screenshots (1440x900 @2x) rendered from the isolated `linger-verify` stack (`pr2094rev`) at commit `3a491daaa`:

- `01-models-page-overview.png`: Redesigned Settings › Models page with discrete GPU VRAM free readout (`12 GB VRAM free`), expanded custom model details, missing-file imported vision model (`Relink…`), and official `Qwen3.5 9B` kept visible in Model Market alongside community `Qwen3.5-9B-GGUF`.
- `02-add-model-download-search.png`: Add model modal — Download tab showing popularity-sorted community results (`owner · downloads`) without guessed sizes or badges.
- `03-add-model-not-found-or-private.png`: Add model modal — Download tab after explicit `owner/repo` submit (`microsoft/ph`) showing `Repository not found or private` with optional `Enter access token` disclosure.
- `04-add-model-probe-guardrail.png`: Add model modal — Download tab after probing `https://huggingface.co/Qwen/Qwen3-14B` with exact-stem GGUF rescue note (`GGUF build for Qwen/Qwen3-14B`), expanded `Size` selector, and Kit fit verdict.
- `05-add-model-from-computer.png`: Add model modal — From this computer tab showing auto-discovered Ollama and LM Studio GGUF models with zero-copy `Add` actions.
- `06-relink-vision-model-dialog.png`: Relink dialog for a moved externally imported vision model.
