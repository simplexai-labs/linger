import { useState, type FormEvent } from "react";
import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { commonMessages } from "@/i18n/common.messages";
import { RichMessage, useT } from "@/i18n/use-translation";

import { wikiMessages as m } from "./wiki.messages";

/** Edits the whole Profile as its Markdown; TeamHub reads it back into the
 * Profile's sections, so the layout hint names what the headings mean. */
export function WikiProfileEditor({
  error,
  revision,
  onCancel,
  onSave,
  pending,
}: {
  error?: string | null;
  revision: { id: string; markdown: string };
  onCancel: () => void;
  onSave: (input: { base_revision_id: string; markdown: string }) => void;
  pending: boolean;
}) {
  // Keep the save precondition tied to the text this draft was opened from.
  const [base] = useState(revision);
  const [draft, setDraft] = useState(base.markdown);
  const t = useT();
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    onSave({ base_revision_id: base.id, markdown: draft });
  };
  return (
    <form
      aria-label={t(m.editProfileForm)}
      className="wiki-profile-edit"
      onSubmit={submit}
    >
      <p className="wiki-profile-edit-hint">
        <RichMessage
          message={m.editHint}
          tags={{ code: (text) => <code>{text}</code> }}
        />
      </p>
      <textarea
        aria-label={t(m.profileMarkdown)}
        className="wiki-profile-edit-markdown ui-field-control"
        disabled={pending}
        onChange={(event) => setDraft(event.target.value)}
        spellCheck
        value={draft}
      />
      <div className="wiki-profile-edit-actions">
        {error ? <FormFeedback tone="danger">{error}</FormFeedback> : null}
        <div className="wiki-profile-edit-buttons">
          <Button disabled={pending} onClick={onCancel}>
            {t(commonMessages.cancel)}
          </Button>
          <Button
            disabled={draft === base.markdown}
            loading={pending}
            tone="primary"
            type="submit"
          >
            {t(commonMessages.save)}
          </Button>
        </div>
      </div>
    </form>
  );
}
