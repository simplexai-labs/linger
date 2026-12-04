// iMessage is not offered to everyone yet: only builds made with
// LINGER_DESKTOP_IMESSAGE=1 include it (see scripts/build-steps.mjs). Other
// builds and tests leave it out, so the SPA never sees `lingerDesktop.imessage`.
declare const __IMESSAGE_ENABLED__: boolean | undefined;
export const IMESSAGE_BUILD_ENABLED: boolean =
  typeof __IMESSAGE_ENABLED__ !== "undefined" && __IMESSAGE_ENABLED__ === true;
