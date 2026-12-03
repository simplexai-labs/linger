export type SettingsSectionRoute =
  | "account"
  | "computers"
  | "models"
  | "phones"
  | "voice"
  | "system"
  | "language";

/**
 * Loads one Settings section lazily on demand so Settings section chunk graphs
 * stay out of the app's initial JavaScript entry bundle.
 */
export async function loadSettingsSectionRoute(section: SettingsSectionRoute) {
  switch (section) {
    case "account":
      return {
        Component: (await import("./account-settings-page"))
          .AccountSettingsPage,
      };
    case "computers":
      return {
        Component: (await import("@/features/local-computer/computers-page"))
          .ComputersPage,
      };
    case "models":
      return {
        Component: (await import("@/features/local-models/local-models-page"))
          .ModelsPage,
      };
    case "phones":
      return {
        Component: (await import("./phones-settings-page")).PhonesSettingsPage,
      };
    case "voice":
      return {
        Component: (
          await import("@/features/voice-settings/voice-settings-page")
        ).VoiceSettingsPage,
      };
    case "system":
      return {
        Component: (
          await import("@/features/system-telemetry/system-telemetry-page")
        ).SystemTelemetryPage,
      };
    case "language":
      return {
        Component: (await import("./language-settings-page"))
          .LanguageSettingsPage,
      };
  }
}
