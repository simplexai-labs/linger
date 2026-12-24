import type { ClipboardEvent } from "react";

import { readDocumentClipboardLink } from "@/features/rooms/files/document-clipboard-link";
import { translate } from "@/i18n/language";
import { composerMessages } from "./composer.messages";
import type { MessageComposerProps } from "./message-composer";
import {
  findPendingDocumentToken,
  formatDocumentToken,
  type MessageDocumentOption,
  parseInternalDocumentLink,
  uniqueDocumentToken,
} from "./message-composer-references";
import {
  type ComposerAttachments,
  filesFromClipboard,
} from "./use-composer-attachments";
import type { ComposerDraft } from "./use-composer-draft";
import type { ComposerPicker } from "./use-composer-picker";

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
    documentOptionsRef,
    pendingCaretRef,
    resolvingDocumentLinksRef,
    selectedDocumentsRef,
    setMessageError,
    setResolvedDocumentOptions,
    setResolvingDocumentLinks,
    submitting,
    updateBody,
  },
  picker: { adjustForBodyReplaced, closePicker },
  resolveDocumentLink,
}: ComposerDocumentPasteInput) {
  function pasteUnresolvedDocumentLink(
    event: ClipboardEvent<HTMLTextAreaElement>,
    link: NonNullable<ReturnType<typeof parseInternalDocumentLink>>,
    pasted: string,
    resolve: NonNullable<MessageComposerProps["resolveDocumentLink"]>,
  ) {
    event.preventDefault();
    const start = event.currentTarget.selectionStart ?? body.length;
    const end = event.currentTarget.selectionEnd ?? start;
    const bodyBeforePaste = body;
    const clipboardLink = readDocumentClipboardLink(
      event.clipboardData,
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
    const provisionalOptions = [
      ...documentOptionsRef.current.filter(
        (option) => option.documentId !== provisional.documentId,
      ),
      provisional,
    ];
    const before = bodyBeforePaste.slice(0, start);
    const after = bodyBeforePaste.slice(end);
    const provisionalToken = uniqueDocumentToken(
      formatDocumentToken(provisional, provisionalOptions),
      formatDocumentToken(provisional),
      selectedDocumentsRef.current,
      provisional.documentId,
    );
    const prefix = before && !/\s$/.test(before) ? " " : "";
    const suffix = !after || !/^\s/.test(after) ? " " : "";
    const tokenStart = before.length + prefix.length;
    const provisionalBody = `${before}${prefix}${provisionalToken}${suffix}${after}`;
    pendingCaretRef.current =
      tokenStart + provisionalToken.length + suffix.length;
    // A same-tick pick or paste must already see this provisional Document.
    documentOptionsRef.current = provisionalOptions;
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
    updateBody(provisionalBody, documentContexts, provisionalOptions);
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
        const options = [
          ...documentOptionsRef.current.filter(
            (option) => option.documentId !== resolved.documentId,
          ),
          resolved,
        ];
        const token = uniqueDocumentToken(
          formatDocumentToken(resolved, options),
          formatDocumentToken(resolved),
          selectedDocumentsRef.current,
          resolved.documentId,
        );
        const replacement = replacePendingDocumentToken(
          bodyRef.current,
          tokenStart,
          provisionalToken,
          token,
        );
        if (replacement.matchStart >= 0) {
          adjustForBodyReplaced({
            start: replacement.matchStart,
            end: replacement.matchStart + provisionalToken.length,
            delta: replacement.body.length - bodyRef.current.length,
          });
        }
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
        // Pin synchronously with setResolvedDocumentOptions so a second
        // resolution in the same tick already sees this Document.
        documentOptionsRef.current = options;
        updateBody(replacement.body, documentContexts, options);
      })
      .catch((error) => {
        const restoration = replacePendingDocumentToken(
          bodyRef.current,
          tokenStart,
          provisionalToken,
          pasted,
        );
        if (restoration.matchStart >= 0) {
          adjustForBodyReplaced({
            start: restoration.matchStart,
            end: restoration.matchStart + provisionalToken.length,
            delta: restoration.body.length - bodyRef.current.length,
          });
        }
        setResolvedDocumentOptions((current) =>
          current.filter(
            (option) => option.documentId !== provisional.documentId,
          ),
        );
        selectedDocumentsRef.current = selectedDocumentsRef.current.filter(
          (item) => item.documentId !== provisional.documentId,
        );
        updateBody(
          restoration.body,
          documentContexts,
          documentOptionsRef.current,
        );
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

  function handlePaste(event: ClipboardEvent<HTMLTextAreaElement>) {
    if (disabled || submitting) return;
    const clipboardFiles = filesFromClipboard(event.clipboardData);
    if (clipboardFiles.length > 0) {
      if (addFiles(clipboardFiles)) event.preventDefault();
      return;
    }
    if (!documentOptionsReady) return;
    const pasted = event.clipboardData.getData("text/plain");
    const link = parseInternalDocumentLink(pasted, window.location.origin);
    if (!link) return;
    const document = documentOptions.find(
      (option) =>
        option.documentId === link.documentId &&
        (!option.tenantId || option.tenantId === link.tenantId),
    );
    if (!document || document.requiresRoomBinding) {
      if (!resolveDocumentLink) return;
      pasteUnresolvedDocumentLink(event, link, pasted, resolveDocumentLink);
      return;
    }

    event.preventDefault();
    const start = event.currentTarget.selectionStart ?? body.length;
    const end = event.currentTarget.selectionEnd ?? start;
    // Re-pasting a Document that already has a (possibly suffixed) token
    // reuses it instead of rebinding that token to a different Document.
    const token =
      selectedDocumentsRef.current.find(
        (item) => item.documentId === document.documentId,
      )?.token ??
      uniqueDocumentToken(
        formatDocumentToken(document, documentOptions),
        formatDocumentToken(document),
        selectedDocumentsRef.current,
        document.documentId,
      );
    const before = body.slice(0, start);
    const after = body.slice(end);
    const prefix = before && !/\s$/.test(before) ? " " : "";
    const suffix = !after || !/^\s/.test(after) ? " " : "";
    const nextBody = `${before}${prefix}${token}${suffix}${after}`;
    pendingCaretRef.current =
      before.length + prefix.length + token.length + suffix.length;
    selectedDocumentsRef.current = [
      ...selectedDocumentsRef.current.filter((item) => item.token !== token),
      {
        documentId: document.documentId,
        token,
      },
    ];
    updateBody(nextBody);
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
  // Only a complete token may be replaced: "@P" inside "@Plan" is a prefix of
  // someone else's token, not the @ query this write came from.
  const matchStart = findPendingDocumentToken(
    body,
    expectedStart,
    pendingToken,
  );
  if (matchStart < 0) return { body, matchStart };
  return {
    body: `${body.slice(0, matchStart)}${replacement}${body.slice(matchStart + pendingToken.length)}`,
    matchStart,
  };
}
