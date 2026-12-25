import { defineMessages } from "@linger/service-kit/messages";

// User-facing localized error messages when a Windows update handoff fails.
export const windowsUpdateMessages = defineMessages("windowsUpdate", {
  applyFailedLockedWithApps:
    "Couldn't finish installing Linger {version} because {apps} is using files. Close {apps} and try again, or save diagnostics for details.",
  applyFailedLocked:
    "Couldn't finish installing Linger {version} because another program is using files. Close other apps and try again, or save diagnostics for details.",
  applyFailedDiskFull:
    "Couldn't finish installing Linger {version} because the drive is out of space. Free up disk space and try again.",
  applyFailedPermission:
    "Couldn't finish installing Linger {version} due to folder permissions. Try again, or save diagnostics for details.",
  applyFailedGeneric:
    "Couldn't finish installing Linger {version}. Try again, or save diagnostics for details.",
});
