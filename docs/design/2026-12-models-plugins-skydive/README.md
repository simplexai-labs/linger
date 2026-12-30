# Two new model features and updated Models, Plugins and Skydive pages

Design proposal only. No product code.

- `overview.png`: the two new features step by step, then the three pages before and after
- [Clickable prototype](https://github.com/choploveme/linger/blob/design-prototype-2026-12/prototype.html): kept outside this repository because of its size. Download it and open it in a browser. All data is simulated.
- `user-flow.svg`: the full flow, including errors and recovery

## New features

| Feature                                         | Entry                          | Steps                                                                              | Pull request |
| ----------------------------------------------- | ------------------------------ | ---------------------------------------------------------------------------------- | ------------ |
| Add your own online model (WHI-1158)            | Add model › Download           | Search or paste a Hugging Face / ModelScope link → check the size → download → Use | #802         |
| Use a model already on your computer (WHI-1691) | Add model › From this computer | Automatic scan → Add, or choose a file or folder → Use                             | #2057, #1752 |

Local model files are never copied or deleted.

## Pages

- **Models**: My Models on top, Model Market below, one Add model button.
- **Plugins**: the same layout as Models. Each row offers one next step.
- **Skydive**: five menus on one page: vision model, speech to text, text to speech, hotkey and mouse speed. Picking an option applies it. Local and BYOK models share one menu. Custom Instructions, Microphone and Clear Task Memory are removed from this page.
- **Skydive capsule**: the same width in every state, so Stop appears where Mic was clicked. Code change: [linger-skydive#108](https://github.com/simplexai-labs/linger-skydive/pull/108).
