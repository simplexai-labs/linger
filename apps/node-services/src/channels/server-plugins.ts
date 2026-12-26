import { manifest } from "./providers/wechat-manifest.js";

// Registration is the only place that imports a specific built-in plugin.
// The Agent can read metadata without loading any transport implementation.
export const serverPlugins = [
  {
    manifest,
    load: async () =>
      (await import("./providers/wechat-plugin.js")).createWeChatPlugin,
  },
];
