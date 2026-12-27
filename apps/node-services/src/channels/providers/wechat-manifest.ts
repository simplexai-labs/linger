import type { ChannelManifest } from "../adapter.js";

export const manifest: ChannelManifest = {
  id: "wechat",
  name: "WeChat",
  pairing_hint: "scan",
  icon_svg:
    '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect fill="#07C160" height="24" rx="6" width="24" /> <path d="M9.6 5.6c-3.15 0-5.7 2.13-5.7 4.75 0 1.49.82 2.82 2.1 3.7l-.52 1.62 1.84-.95c.72.24 1.49.38 2.28.38.3 0 .59-.02.88-.06-.18-.48-.28-1-.28-1.54 0-2.55 2.4-4.62 5.36-4.62.28 0 .56.02.83.06-.62-1.95-2.78-3.34-6.79-3.34z" fill="#FFFFFF" /> <circle cx="7.7" cy="9.4" fill="#07C160" r="0.85" /> <circle cx="11.4" cy="9.4" fill="#07C160" r="0.85" /> <path d="M15.4 10.1c-2.55 0-4.62 1.72-4.62 3.85 0 2.13 2.07 3.85 4.62 3.85.64 0 1.25-.11 1.81-.3l1.48.77-.42-1.31c1.05-.72 1.75-1.8 1.75-3.01 0-2.13-2.07-3.85-4.62-3.85z" fill="#FFFFFF" /> <circle cx="13.9" cy="13.3" fill="#07C160" r="0.72" /> <circle cx="16.9" cy="13.3" fill="#07C160" r="0.72" /> </svg>',
  capabilities: ["text", "image", "file", "typing"],
  max_text_chars: 3800,
};
