import type { ClipboardEvent } from "react";

import { readDocumentClipboardLink } from "@/features/rooms/files/document-clipboard-link";
import { translate } from "@/i18n/language";
import {
  composerReferenceReplacement,
  type ComposerTextInput,
} from "./composer-text-input";
import { composerMessages } from "./composer.messages";
import type { MessageComposerProps } from "./message-composer";
import {
  formatDocumentToken,
  type MessageDocumentOption,
  parseInternalDocumentLink,
} from "./message-composer-references";
import {
  type ComposerAttachments,
  filesFromClipboard,
} from "./use-composer-attachments";
import type { ComposerDraft } from "./use-composer-draft";
import type { ComposerPicker } from "./use-composer-picker";

interface ComposerPasteEvent extends Pick<ClipboardEvent, "preventDefault"> {
  clipboardData: DataTransfer | null;
}

export interface ComposerDocumentPasteInput {
  attachments: ComposerAttachments;
  disabled: boolean;
  documentOptionsReady?: boolean;
  draft: ComposerDraft;
  picker: ComposerPicker;
  resolveDocumentLink?: MessageComposerProps["resolveDocumentLink"];
}

/**
 * Pastes clipboard files as attachments and internal Document links as
 * structured Document tokens, resolving links the catalog cannot authorize.
 */
export function useComposerDocumentPaste({
  attachments: { addFiles },
  disabled,
  documentOptionsReady,
  draft: {
    body,
    bodyRef,
    documentContexts,
    documentOptions,
    pendingCaretRef,
    resolvingDocumentLinksRef,
    selectedDocumentsRef,
    setMessageError,
    setResolvedDocumentOptions,
    setResolvingDocumentLinks,
    submitting,
    updateBody,
  },
  picker: { closePicker },
  resolveDocumentLink,
}: ComposerDocumentPasteInput) {
  function pasteUnresolvedDocumentLink(
    event: ComposerPasteEvent,
    clipboardData: DataTransfer,
    input: ComposerTextInput,
    link: NonNullable<ReturnType<typeof parseInternalDocumentLink>>,
    pasted: string,
    resolve: NonNullable<MessageComposerProps["resolveDocumentLink"]>,
  ) {
    event.preventDefault();
    const start = input.selectionStart ?? body.length;
    const end = input.selectionEnd ?? start;
    const bodyBeforePaste = body;
    const clipboardLink = readDocumentClipboardLink(
      clipboardData,
      window.location.origin,
    );
    const provisional: MessageDocumentOption = {
      documentId: link.documentId,
      name:
        clipboardLink?.title ??
        translate(composerMessages.documentFallbackName),
      tenantId: link.tenantId,
      updatedAt: "",
    };
    const provisionalOptions = [...documentOptions, provisional];
    const before = bodyBeforePaste.slice(0, start);
    const after = bodyBeforePaste.slice(end);
    const provisionalToken = formatDocumentToken(
      provisional,
      provisionalOptions,
    );
    const prefix = before && !/\s$/.test(before) ? " " : "";
    const suffix = !after || !/^\s/.test(after) ? " " : "";
    const tokenStart = before.length + prefix.length;
    const next = composerReferenceReplacement(
      input,
      bodyBeforePaste,
      { start, end },
      {
        body: `${before}${prefix}${provisionalToken}${suffix}${after}`,
        cursor: tokenStart + provisionalToken.length + suffix.length,
      },
      provisionalToken,
    );
    pendingCaretRef.current = next.cursor;
    setResolvedDocumentOptions((current) => [
      ...current.filter(
        (option) => option.documentId !== provisional.documentId,
      ),
      provisional,
    ]);
    selectedDocumentsRef.current = [
      ...selectedDocumentsRef.current.filter(
        (item) => item.documentId !== provisional.documentId,
      ),
      { documentId: provisional.documentId, token: provisionalToken },
    ];
    updateBody(next.body, documentContexts, provisionalOptions);
    closePicker();
    resolvingDocumentLinksRef.current += 1;
    setResolvingDocumentLinks(resolvingDocumentLinksRef.current);
    void resolve(link)
      .then((resolved) => {
        if (
          resolved.documentId !== link.documentId ||
          (resolved.tenantId !== undefined &&
            resolved.tenantId !== link.tenantId)
        ) {
          throw new Error(translate(composerMessages.documentCannotBeShared));
        }
        const options = [...documentOptions, resolved];
        const token = formatDocumentToken(resolved, options);
        const nextBody = replacePendingDocumentToken(
          bodyRef.current,
          tokenStart,
          provisionalToken,
          token,
        );
        setResolvedDocumentOptions((current) => [
          ...current.filter(
            (option) => option.documentId !== resolved.documentId,
          ),
          resolved,
        ]);
        selectedDocumentsRef.current = [
          ...selectedDocumentsRef.current.filter(
            (item) => item.documentId !== resolved.documentId,
          ),
          { documentId: resolved.documentId, token },
        ];
        updateBody(nextBody, documentContexts, options);
      })
      .catch((error) => {
        const restoredBody = replacePendingDocumentToken(
          bodyRef.current,
          tokenStart,
          provisionalToken,
          pasted,
        );
        setResolvedDocumentOptions((current) =>
          current.filter(
            (option) => option.documentId !== provisional.documentId,
          ),
        );
        selectedDocumentsRef.current = selectedDocumentsRef.current.filter(
          (item) => item.documentId !== provisional.documentId,
        );
        updateBody(restoredBody, documentContexts, documentOptions);
        setMessageError(
          error instanceof Error
            ? error.message
            : translate(composerMessages.documentCannotBeShared),
        );
      })
      .finally(() => {
        resolvingDocumentLinksRef.current = Math.max(
          0,
          resolvingDocumentLinksRef.current - 1,
        );
        setResolvingDocumentLinks(resolvingDocumentLinksRef.current);
      });
  }

  function handlePaste(event: ComposerPasteEvent, input: ComposerTextInput) {
    const { clipboardData } = event;
    if (disabled || submitting || !clipboardData) return;
    const clipboardFiles = filesFromClipboard(clipboardData);
    if (clipboardFiles.length > 0) {
      if (addFiles(clipboardFiles)) event.preventDefault();
      return;
    }
    if (!documentOptionsReady) return;
    const pasted = clipboardData.getData("text/plain");
    const link = parseInternalDocumentLink(pasted, window.location.origin);
    if (!link) return;
    const document = documentOptions.find(
      (option) =>
        option.documentId === link.documentId &&
        (!option.tenantId || option.tenantId === link.tenantId),
    );
    if (!document || document.requiresRoomBinding) {
      if (!resolveDocumentLink) return;
      pasteUnresolvedDocumentLink(
        event,
        clipboardData,
        input,
        link,
        pasted,
        resolveDocumentLink,
      );
      return;
    }

    event.preventDefault();
    const start = input.selectionStart ?? body.length;
    const end = input.selectionEnd ?? start;
    const token = formatDocumentToken(document, documentOptions);
    const before = body.slice(0, start);
    const after = body.slice(end);
    const prefix = before && !/\s$/.test(before) ? " " : "";
    const suffix = !after || !/^\s/.test(after) ? " " : "";
    const next = composerReferenceReplacement(
      input,
      body,
      { start, end },
      {
        body: `${before}${prefix}${token}${suffix}${after}`,
        cursor: before.length + prefix.length + token.length + suffix.length,
      },
      token,
    );
    pendingCaretRef.current = next.cursor;
    selectedDocumentsRef.current = [
      ...selectedDocumentsRef.current.filter((item) => item.token !== token),
      {
        documentId: document.documentId,
        token,
      },
    ];
    updateBody(next.body);
    closePicker();
  }

  return { handlePaste };
}

function replacePendingDocumentToken(
  body: string,
  expectedStart: number,
  pendingToken: string,
  replacement: string,
) {
  if (
    body.slice(expectedStart, expectedStart + pendingToken.length) ===
    pendingToken
  ) {
    return `${body.slice(0, expectedStart)}${replacement}${body.slice(expectedStart + pendingToken.length)}`;
  }
  const match = body.indexOf(pendingToken);
  if (match < 0 || match !== body.lastIndexOf(pendingToken)) return body;
  return `${body.slice(0, match)}${replacement}${body.slice(match + pendingToken.length)}`;
}
