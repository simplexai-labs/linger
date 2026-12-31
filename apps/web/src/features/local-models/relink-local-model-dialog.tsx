import { FileImportIcon } from "@hugeicons/core-free-icons";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useEffect, useMemo, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { Field } from "@/components/ui/field";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";
import { isImeComposition } from "@/lib/ime";

import { getDesktopLocalModelsPicker } from "./desktop-local-models-storage";
import { localImportMessages as im } from "./local-import.messages";
import {
  localImportErrorCopy,
  missingReasonCopy,
  relinkLocalModel,
} from "./local-import-queries";
import { type LocalModel, localModelsQueryKey } from "./local-models-queries";
import { modelBaseName } from "./local-models-rules";

interface RelinkLocalModelDialogProps {
  readonly computerId: string;
  readonly isLocalDesktop: boolean;
  readonly model: LocalModel;
  readonly onClose: () => void;
  readonly tenantId: string;
}

export function RelinkLocalModelDialog({
  computerId,
  isLocalDesktop,
  model,
  onClose,
  tenantId,
}: RelinkLocalModelDialogProps) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const desktopPicker = useMemo(
    () => (isLocalDesktop ? getDesktopLocalModelsPicker() : null),
    [isLocalDesktop],
  );
  const previousPath = model.local_import?.primary_path ?? "";
  const previousMmproj = model.local_import?.mmproj_path ?? "";
  const [primaryPath, setPrimaryPath] = useState(previousPath);
  const [editedMmproj, setEditedMmproj] = useState<string | null>(null);
  const [clearMmproj, setClearMmproj] = useState(false);
  const [errorText, setErrorText] = useState<string | null>(null);
  const [pickerBusy, setPickerBusy] = useState(false);
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);
  // The saved projector belongs to the old file, so a moved file starts empty.
  const movedPrimary = primaryPath.trim() !== previousPath.trim();
  const mmprojPath = editedMmproj ?? (movedPrimary ? "" : previousMmproj);

  const relinkMutation = useMutation({
    mutationFn: () => {
      const trimmedMmproj = mmprojPath.trim();
      // With a moved file, an empty projector is omitted so the Kit finds it.
      const shouldClearMmproj =
        clearMmproj ||
        (!movedPrimary && Boolean(previousMmproj) && trimmedMmproj === "");
      return relinkLocalModel(client, tenantId, computerId, {
        ...(shouldClearMmproj
          ? { clear_mmproj: true }
          : trimmedMmproj
            ? { mmproj_path: trimmedMmproj }
            : {}),
        model_id: model.id,
        primary_path: primaryPath.trim(),
      });
    },
    onError: (error) => {
      if (!mountedRef.current) return;
      setErrorText(
        error instanceof TeamHubError
          ? localImportErrorCopy(error.code, t)
          : t(im.errorFailed),
      );
    },
    onMutate: () => {
      setErrorText(null);
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({
        queryKey: localModelsQueryKey(tenantId, computerId),
      });
      if (mountedRef.current) {
        onClose();
      }
    },
  });

  async function handlePickFile() {
    if (!desktopPicker?.pickModelFile || pickerBusy) return;
    setErrorText(null);
    setPickerBusy(true);
    try {
      const picked = await desktopPicker.pickModelFile();
      if (!mountedRef.current) return;
      if (!picked.ok) {
        if (picked.code !== "CANCELLED") {
          setErrorText(t(im.pickerFailed));
        }
        return;
      }
      setPrimaryPath(picked.path);
    } catch {
      if (mountedRef.current) {
        setErrorText(t(im.pickerFailed));
      }
    } finally {
      if (mountedRef.current) {
        setPickerBusy(false);
      }
    }
  }

  async function handlePickMmprojFile() {
    if (!desktopPicker?.pickModelFile || pickerBusy) return;
    setErrorText(null);
    setPickerBusy(true);
    try {
      const picked = await desktopPicker.pickModelFile();
      if (!mountedRef.current) return;
      if (!picked.ok) {
        if (picked.code !== "CANCELLED") {
          setErrorText(t(im.pickerFailed));
        }
        return;
      }
      setClearMmproj(false);
      setEditedMmproj(picked.path);
    } catch {
      if (mountedRef.current) {
        setErrorText(t(im.pickerFailed));
      }
    } finally {
      if (mountedRef.current) {
        setPickerBusy(false);
      }
    }
  }

  function handleSubmit(event: FormEvent) {
    event.preventDefault();
    if (!primaryPath.trim() || relinkMutation.isPending) return;
    relinkMutation.mutate();
  }

  const formId = "relink-local-model-form";

  return (
    <ModalDialog
      closeOnBackdrop
      description={t(im.relinkDescription)}
      footer={
        <>
          <Button
            disabled={relinkMutation.isPending}
            onClick={onClose}
            size="compact"
            tone="secondary"
          >
            {t(commonMessages.cancel)}
          </Button>
          <Button
            disabled={!primaryPath.trim() || relinkMutation.isPending}
            form={formId}
            loading={relinkMutation.isPending}
            size="compact"
            tone="primary"
            type="submit"
          >
            {t(im.relinkConfirm)}
          </Button>
        </>
      }
      onClose={onClose}
      size="sm"
      title={t(im.relinkTitle, { name: modelBaseName(model) })}
    >
      <form
        className="space-y-4 px-5 py-4"
        data-relink-dialog=""
        id={formId}
        onSubmit={handleSubmit}
      >
        {errorText ? (
          <FormFeedback tone="danger">{errorText}</FormFeedback>
        ) : null}

        {previousPath ? (
          <div className="space-y-1 rounded-xl bg-muted/45 px-3 py-2.5 text-xs">
            <span className="block font-medium text-muted-foreground">
              {t(im.relinkCurrentPathLabel)}
            </span>
            <code className="block break-all font-mono text-xs text-foreground/90">
              {previousPath}
            </code>
            <p className="text-app-danger">
              {missingReasonCopy(model.local_import?.missing_reason, t)}
            </p>
          </div>
        ) : null}

        <div className="space-y-2">
          <Field
            data-autofocus=""
            disabled={relinkMutation.isPending}
            label={t(im.relinkNewPathLabel)}
            labelAction={
              desktopPicker?.pickModelFile ? (
                <button
                  className="inline-flex items-center gap-1 text-xs font-medium text-app-link hover:underline"
                  disabled={relinkMutation.isPending || pickerBusy}
                  onClick={() => void handlePickFile()}
                  type="button"
                >
                  <Icon icon={FileImportIcon} size={14} />
                  {t(im.chooseFileAction)}
                </button>
              ) : undefined
            }
            onChange={(event) => {
              setErrorText(null);
              setPrimaryPath(event.target.value);
            }}
            onKeyDown={(event) => {
              if (event.key === "Enter" && isImeComposition(event)) {
                event.preventDefault();
              }
            }}
            placeholder={t(im.relinkNewPathPlaceholder)}
            value={primaryPath}
          />

          <Field
            disabled={relinkMutation.isPending || clearMmproj}
            label={t(im.relinkMmprojLabel)}
            labelAction={
              desktopPicker?.pickModelFile && !clearMmproj ? (
                <button
                  className="inline-flex items-center gap-1 text-xs font-medium text-app-link hover:underline"
                  disabled={relinkMutation.isPending || pickerBusy}
                  onClick={() => void handlePickMmprojFile()}
                  type="button"
                >
                  <Icon icon={FileImportIcon} size={14} />
                  {t(im.chooseFileAction)}
                </button>
              ) : undefined
            }
            onChange={(event) => {
              setErrorText(null);
              setEditedMmproj(event.target.value);
            }}
            onKeyDown={(event) => {
              if (event.key === "Enter" && isImeComposition(event)) {
                event.preventDefault();
              }
            }}
            placeholder={t(im.relinkMmprojPlaceholder)}
            value={clearMmproj ? "" : mmprojPath}
          />

          {previousMmproj ? (
            <label className="flex items-center gap-2 text-xs text-muted-foreground">
              <input
                checked={clearMmproj}
                className="rounded border-border"
                disabled={relinkMutation.isPending}
                onChange={(event) => {
                  setErrorText(null);
                  setClearMmproj(event.target.checked);
                }}
                type="checkbox"
              />
              <span>{t(im.relinkClearMmproj)}</span>
            </label>
          ) : null}
        </div>
      </form>
    </ModalDialog>
  );
}
