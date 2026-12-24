import type { ClipboardEvent } from "react";

import { readDocumentClipboardLink } from "@/features/rooms/files/document-clipboard-link";
import { findTeamHubMessageTokenMatches } from "@/features/teamhub/teamhub-message-content";
import { translate } from "@/i18n/language";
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
  picker: { closePicker },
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
    const provisionalOptions = [...documentOptions, provisional];
    const before = bodyBeforePaste.slice(0, start);
    const after = bodyBeforePaste.slice(end);
    const provisionalToken = uniqueDocumentToken(
      formatDocumentToken(provisional, provisionalOptions),
      formatDocumentToken(provisional),
      selectedDocumentsRef,
      provisional.documentId,
    );
    const prefix = before && !/\s$/.test(before) ? " " : "";
    const suffix = !after || !/^\s/.test(after) ? " " : "";
    const tokenStart = before.length + prefix.length;
    const provisionalBody = `${before}${prefix}${provisionalToken}${suffix}${after}`;
    pendingCaretRef.current =
      tokenStart + provisionalToken.length + suffix.length;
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
        const options = [...documentOptionsRef.current, resolved];
        // Two links resolved in a row can mint the same token for different
        // Documents: each resolution only sees its own options. Never let a
        // second Document take a token already used in this draft.
        const token = uniqueDocumentToken(
          formatDocumentToken(resolved, options),
          formatDocumentToken(resolved),
          selectedDocumentsRef,
          resolved.documentId,
        );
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
        // Pin synchronously with setResolvedDocumentOptions so a second
        // resolution in the same tick already sees this Document.
        documentOptionsRef.current = options;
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
        updateBody(restoredBody, documentContexts, documentOptionsRef.current);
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
        selectedDocumentsRef,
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

/** Keeps a token unique among the draft's current Document references. */
function uniqueDocumentToken(
  candidate: string,
  base: string,
  selectedDocumentsRef: {
    current: { documentId: string; token: string }[];
  },
  documentId: string,
): string {
  const used = new Set(
    selectedDocumentsRef.current
      .filter((item) => item.documentId !== documentId)
      .map((item) => item.token),
  );
  if (!used.has(candidate)) return candidate;
  let token = base;
  let suffix = 2;
  while (used.has(token)) {
    token = `${base}_${suffix}`;
    suffix += 1;
  }
  return token;
}

function replacePendingDocumentToken(
  body: string,
  expectedStart: number,
  pendingToken: string,
  replacement: string,
) {
  // Only a complete token may be replaced: "@P" inside "@Plan" is a prefix of
  // someone else's token, not the @ query this write came from.
  const matches = findTeamHubMessageTokenMatches(body, [pendingToken]);
  const match =
    matches.find((m) => m.index === expectedStart) ??
    (matches.length === 1 ? matches[0] : undefined);
  if (!match) return body;
  return `${body.slice(0, match.index)}${replacement}${body.slice(match.index + pendingToken.length)}`;
}
