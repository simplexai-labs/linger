import { Button } from "@/components/ui/button";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

/** Confirms that a saved address and key leave the Computer. */
export function RemoveConnectionDialog({
  description,
  disabled,
  onClose,
  onConfirm,
  title,
}: {
  description: string;
  disabled: boolean;
  onClose: () => void;
  onConfirm: () => void;
  title: string;
}) {
  const t = useT();
  return (
    <ModalDialog
      footer={
        <>
          <Button onClick={onClose} type="button">
            {t(commonMessages.cancel)}
          </Button>
          <Button
            data-voice-risk="never"
            disabled={disabled}
            onClick={onConfirm}
            tone="danger"
            type="button"
          >
            {t(commonMessages.remove)}
          </Button>
        </>
      }
      onClose={onClose}
      size="md"
      title={title}
    >
      <p className="px-5 py-4 text-sm text-muted-foreground">{description}</p>
    </ModalDialog>
  );
}
