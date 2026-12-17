import { type ClipboardEvent, useLayoutEffect, useRef } from "react";

import { readDocumentClipboardLink } from "@/features/rooms/files/document-clipboard-link";
import { findTeamHubMessageTokenMatches } from "@/features/teamhub/teamhub-message-content";
import { translate } from "@/i18n/language";
import { composerMessages } from "./composer.messages";
import type { MessageComposerProps } from "./message-composer";
import {
  availableDocumentToken,
  draftDocumentToken,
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
  draft,
  picker: { closePicker },
  resolveDocumentLink,
}: ComposerDocumentPasteInput) {
  // Link lookups can finish in any order. Each completion must validate the
  // draft against the catalog that includes the other pastes and picks.
  const latestDraft = useRef(draft);
  useLayoutEffect(() => {
    latestDraft.current = draft;
  });
  const {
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
  } = draft;

  // Repeated pastes share one lookup, but each placeholder owns its URL.
  interface Paste {
    url: string;
    start: number;
  }
  const pending = useRef(new Map<string, Map<string, Paste>>());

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
    const provisionalToken = availableDocumentToken(
      provisional,
      provisionalOptions,
      selectedDocumentsRef.current,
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
      ...selectedDocumentsRef.current,
      { documentId: provisional.documentId, token: provisionalToken },
    ];
    updateBody(provisionalBody, documentContexts, provisionalOptions);
    closePicker();
    const occurrence = { url: pasted, start: tokenStart };
    const existing = pending.current.get(link.documentId);
    if (existing) {
      existing.set(provisionalToken, occurrence);
      return;
    }
    const pastes = new Map([[provisionalToken, occurrence]]);
    pending.current.set(link.documentId, pastes);
    resolvingDocumentLinksRef.current += 1;
    setResolvingDocumentLinks(resolvingDocumentLinksRef.current);

    function settle(resolved?: MessageDocumentOption) {
      const current = latestDraft.current;
      const options = resolved
        ? [...current.documentOptions, resolved]
        : current.documentOptions;
      const active = new Map<string, Paste>();
      const remaining = selectedDocumentsRef.current.filter((item) => {
        const paste = pastes.get(item.token);
        if (item.documentId !== link.documentId || !paste) return true;
        active.set(item.token, paste);
        return false;
      });
      if (!active.size) return false;
      const token = resolved
        ? draftDocumentToken(resolved, options, remaining)
        : undefined;
      const text = bodyRef.current;
      let next = "";
      let cursor = 0;
      const matches = findTeamHubMessageTokenMatches(text, active.keys());
      const counts = new Map<string, number>();
      for (const { token } of matches)
        counts.set(token, (counts.get(token) ?? 0) + 1);
      for (const match of matches) {
        const paste = active.get(match.token)!;
        // A literal copy elsewhere in the text is not a second paste.
        if (counts.get(match.token) !== 1 && match.index !== paste.start)
          continue;
        next += text.slice(cursor, match.index) + (token ?? paste.url);
        cursor = match.index + match.token.length;
      }
      if (token) remaining.push({ documentId: link.documentId, token });
      selectedDocumentsRef.current = remaining;
      current.updateBody(
        next + text.slice(cursor),
        current.documentContexts,
        options,
      );
      return true;
    }
    void resolve(link)
      .then((resolved) => {
        if (
          resolved.documentId !== link.documentId ||
          (resolved.tenantId !== undefined &&
            resolved.tenantId !== link.tenantId)
        ) {
          throw new Error(translate(composerMessages.documentCannotBeShared));
        }
        setResolvedDocumentOptions((current) => [
          ...current.filter(
            (option) => option.documentId !== resolved.documentId,
          ),
          resolved,
        ]);
        settle(resolved);
      })
      .catch((error) => {
        setResolvedDocumentOptions((current) =>
          current.filter(
            (option) => option.documentId !== provisional.documentId,
          ),
        );
        if (!settle()) return;
        setMessageError(
          error instanceof Error
            ? error.message
            : translate(composerMessages.documentCannotBeShared),
        );
      })
      .finally(() => {
        pending.current.delete(link.documentId);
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
      (option) => option.documentId === link.documentId,
    );
    if (document?.tenantId && document.tenantId !== link.tenantId) return;
    const alreadyResolved =
      document?.requiresRoomBinding &&
      selectedDocumentsRef.current.some(
        (item) => item.documentId === link.documentId,
      ) &&
      draft.resolvedDocumentOptions.some(
        (option) =>
          option.documentId === link.documentId &&
          option.tenantId === link.tenantId,
      );
    if (
      !document ||
      pending.current.has(link.documentId) ||
      (document.requiresRoomBinding && !alreadyResolved)
    ) {
      if (!resolveDocumentLink) return;
      pasteUnresolvedDocumentLink(event, link, pasted, resolveDocumentLink);
      return;
    }

    event.preventDefault();
    const start = event.currentTarget.selectionStart ?? body.length;
    const end = event.currentTarget.selectionEnd ?? start;
    const token = draftDocumentToken(
      document,
      documentOptions,
      selectedDocumentsRef.current,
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
