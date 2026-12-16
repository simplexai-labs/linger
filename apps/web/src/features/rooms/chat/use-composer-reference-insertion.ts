import type { TeamHubActorRef } from "@/features/teamhub/teamhub-types";
import { translate } from "@/i18n/language";
import { composerMessages } from "./composer.messages";
import type { MessageComposerProps } from "./message-composer";
import {
  findPendingDocumentToken,
  formatDocumentToken,
  formatSkillToken,
  type MessageDocumentOption,
  type MessageSkillOption,
  replaceComposerToken,
  uniqueDocumentToken,
} from "./message-composer-references";
import { formatMentionToken, replaceMessageMention } from "./message-mentions";
import type { ComposerDraft } from "./use-composer-draft";
import type { AtPickerItem, ComposerPicker } from "./use-composer-picker";

export interface ComposerReferenceInsertionInput {
  draft: ComposerDraft;
  picker: ComposerPicker;
  resolveDocumentLink?: MessageComposerProps["resolveDocumentLink"];
  skillOptions: MessageSkillOption[];
}

/** Inserts picked or imperatively added people, Documents, and Skills. */
export function useComposerReferenceInsertion({
  draft: {
    body,
    bodyRef,
    documentContexts,
    documentOptionsRef,
    pendingCaretRef,
    resolvingDocumentLinksRef,
    selectedDocumentsRef,
    selectedMentionsRef,
    selectedSkillsRef,
    setMessageError,
    setResolvedDocumentOptions,
    setResolvingDocumentLinks,
    textareaRef,
    updateBody,
  },
  picker: {
    adjustForBodyReplaced,
    applyMentionQuery,
    closePicker,
    mentionQuery,
    setMentionSelection,
    setSkillQuery,
    skillQuery,
  },
  resolveDocumentLink,
  skillOptions,
}: ComposerReferenceInsertionInput) {
  function insertMention(actor: TeamHubActorRef) {
    if (!mentionQuery) {
      return;
    }

    const next = replaceMessageMention(body, mentionQuery, actor);
    pendingCaretRef.current = next.cursor;
    selectedDocumentsRef.current = selectedDocumentsRef.current.filter(
      (item) => item.token !== formatMentionToken(actor),
    );
    if (!selectedMentionsRef.current.some((item) => item.id === actor.id)) {
      selectedMentionsRef.current = [...selectedMentionsRef.current, actor];
    }
    updateBody(next.body);
    closePicker();
    setMentionSelection(0);
  }

  function insertAtPickerItem(item: AtPickerItem) {
    if (item.kind === "actor") {
      insertMention(item.actor);
      return;
    }
    insertDocument(item.document);
  }

  function insertDocument(document: MessageDocumentOption) {
    if (!mentionQuery) return;
    if (document.requiresRoomBinding) {
      if (!resolveDocumentLink || !document.tenantId) {
        setMessageError(translate(composerMessages.documentCannotBeShared));
        return;
      }
      const selection = mentionQuery;
      const initialBody = body;
      resolvingDocumentLinksRef.current += 1;
      setResolvingDocumentLinks(resolvingDocumentLinksRef.current);
      setMessageError(null);
      closePicker();
      void resolveDocumentLink({
        bindToRoom: true,
        documentId: document.documentId,
        tenantId: document.tenantId,
      })
        .then((resolved) => {
          // Include the resolved Document itself in the options used for the
          // token: a searched Document may have left the catalog by now, and
          // formatDocumentToken falls back to "@document" when it is missing.
          const nextOptions = [
            ...documentOptionsRef.current.filter(
              (item) => item.documentId !== resolved.documentId,
            ),
            resolved,
          ];
          const tokenCandidate = formatDocumentToken(resolved, nextOptions);
          // The draft may have moved on: another insertion resolved, or the
          // user kept typing. Find the @ query this pick came from only where
          // it still stands, and replace it with the live separator rules.
          const pendingToken = initialBody.slice(
            selection.start,
            selection.end,
          );
          // findMessageMentionQuery looks only before the caret. If existing
          // text starts with a word, include that tail in the complete-token
          // anchor while replacing only the original query below.
          const followingWord =
            initialBody.slice(selection.end).match(/^[\p{L}\p{N}_-]+/u)?.[0] ??
            "";
          const matchStart = findPendingDocumentToken(
            bodyRef.current,
            selection.start,
            pendingToken + followingWord,
          );
          if (matchStart < 0) return;
          // Two concurrently resolved Documents can share a name; never let
          // the later one take a token already used by another Document.
          const token = uniqueDocumentToken(
            tokenCandidate,
            formatDocumentToken(resolved),
            selectedDocumentsRef.current,
            resolved.documentId,
          );
          const next = replaceComposerToken(
            bodyRef.current,
            {
              start: matchStart,
              end: matchStart + pendingToken.length,
              query: "",
            },
            token,
          );
          // An async resolution changes the body length, so any open picker's
          // @ or / query offsets must shift with it instead of pointing at the
          // old text (the replaced region is [matchStart, matchEnd)).
          adjustForBodyReplaced({
            start: matchStart,
            end: matchStart + pendingToken.length,
            delta: next.body.length - bodyRef.current.length,
          });
          // Only move the caret when the body actually changed and the caret
          // still sits at the live match end (collapsed selection), so a
          // no-op replacement or a moved caret never teleports it.
          const matchEnd = matchStart + pendingToken.length;
          if (
            next.body !== bodyRef.current &&
            textareaRef.current?.selectionStart === matchEnd &&
            textareaRef.current?.selectionEnd === matchEnd
          ) {
            pendingCaretRef.current = next.cursor;
          }
          setResolvedDocumentOptions((current) => [
            ...current.filter(
              (item) => item.documentId !== resolved.documentId,
            ),
            resolved,
          ]);
          selectedDocumentsRef.current = [
            ...selectedDocumentsRef.current.filter(
              (item) => item.documentId !== resolved.documentId,
            ),
            { documentId: resolved.documentId, token },
          ];
          // Pin synchronously with setResolvedDocumentOptions: a second
          // resolution in the same tick must already see this Document.
          documentOptionsRef.current = nextOptions;
          updateBody(next.body, documentContexts, nextOptions);
        })
        .catch(() =>
          setMessageError(translate(composerMessages.documentShareFailed)),
        )
        .finally(() => {
          resolvingDocumentLinksRef.current = Math.max(
            0,
            resolvingDocumentLinksRef.current - 1,
          );
          setResolvingDocumentLinks(resolvingDocumentLinksRef.current);
        });
      return;
    }
    const nextOptions = [
      ...documentOptionsRef.current.filter(
        (item) => item.documentId !== document.documentId,
      ),
      document,
    ];
    const token =
      selectedDocumentsRef.current.find(
        (item) => item.documentId === document.documentId,
      )?.token ??
      uniqueDocumentToken(
        formatDocumentToken(document, nextOptions),
        formatDocumentToken(document),
        selectedDocumentsRef.current,
        document.documentId,
      );
    const next = replaceComposerToken(body, mentionQuery, token);
    pendingCaretRef.current = next.cursor;
    // Pin the selection: the catalog may drop it once the search query closes.
    setResolvedDocumentOptions((current) => [
      ...current.filter((item) => item.documentId !== document.documentId),
      document,
    ]);
    selectedMentionsRef.current = selectedMentionsRef.current.filter(
      (actor) => formatMentionToken(actor) !== token,
    );
    selectedDocumentsRef.current = [
      ...selectedDocumentsRef.current.filter((item) => item.token !== token),
      {
        documentId: document.documentId,
        token,
      },
    ];
    documentOptionsRef.current = nextOptions;
    updateBody(next.body, documentContexts, nextOptions);
    applyMentionQuery(null);
    setSkillQuery(null);
  }

  function insertSkill(skill: MessageSkillOption) {
    if (!skillQuery) return;
    const token = formatSkillToken(skill, skillOptions);
    const next = replaceComposerToken(body, skillQuery, token);
    pendingCaretRef.current = next.cursor;
    selectedSkillsRef.current = [
      ...selectedSkillsRef.current.filter(
        (item) => !(item.target === skill.agent.id && item.token === token),
      ),
      {
        manifestVersion: skill.manifestVersion,
        skillId: skill.skillId,
        target: skill.agent.id,
        token,
      },
    ];
    updateBody(next.body);
    setSkillQuery(null);
  }

  function insertMentionAtCursor(actor: TeamHubActorRef) {
    const textarea = textareaRef.current;
    const cursor = textarea?.selectionStart ?? body.length;
    const before = body.slice(0, cursor);
    const after = body.slice(textarea?.selectionEnd ?? cursor);
    const prefix = before.length > 0 && !/\s$/.test(before) ? " " : "";
    const suffix = after.length === 0 || !/^\s/.test(after) ? " " : "";
    const token = formatMentionToken(actor);
    const nextBody = `${before}${prefix}${token}${suffix}${after}`;
    pendingCaretRef.current =
      before.length + prefix.length + token.length + suffix.length;
    if (!selectedMentionsRef.current.some((item) => item.id === actor.id)) {
      selectedMentionsRef.current = [...selectedMentionsRef.current, actor];
    }
    updateBody(nextBody);
    applyMentionQuery(null);
    setSkillQuery(null);
  }

  return {
    insertAtPickerItem,
    insertMentionAtCursor,
    insertSkill,
  };
}

export type ComposerReferenceInsertion = ReturnType<
  typeof useComposerReferenceInsertion
>;
