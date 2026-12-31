import { ImageUpload01Icon } from "@hugeicons/core-free-icons";

import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { HUMAN_AVATAR_SOURCES } from "@/features/rooms/members/human-avatar";
import { useT } from "@/i18n/use-translation";

import { accountSettingsMessages } from "./account-settings.messages";

const tileClassName =
  "aspect-square overflow-hidden rounded-[20%] outline-none transition-transform hover:scale-105 focus-visible:ring-2 focus-visible:ring-app-focus motion-reduce:transition-none";

/** The Human's avatar gallery: the default figures, then an upload of their own. */
export function AvatarPickerDialog({
  onClose,
  onPick,
  onUpload,
}: {
  onClose: () => void;
  onPick: (source: string) => void;
  onUpload: () => void;
}) {
  const t = useT();
  return (
    <ModalDialog
      closeOnBackdrop
      onClose={onClose}
      size="sm"
      title={t(accountSettingsMessages.changeAvatar)}
    >
      <div className="grid grid-cols-4 gap-3 px-5 py-4 sm:grid-cols-5">
        {HUMAN_AVATAR_SOURCES.map((source, index) => (
          <button
            aria-label={t(accountSettingsMessages.avatarOption, {
              number: index + 1,
            })}
            className={tileClassName}
            key={source}
            onClick={() => onPick(source)}
            type="button"
          >
            <img alt="" className="size-full" draggable={false} src={source} />
          </button>
        ))}
        <button
          aria-label={t(accountSettingsMessages.uploadProfilePhoto)}
          className={`${tileClassName} flex items-center justify-center border border-dashed border-border-hover text-muted-foreground hover:bg-muted/70 hover:text-foreground`}
          onClick={onUpload}
          title={t(accountSettingsMessages.uploadProfilePhoto)}
          type="button"
        >
          <Icon icon={ImageUpload01Icon} size={20} />
        </button>
      </div>
    </ModalDialog>
  );
}
