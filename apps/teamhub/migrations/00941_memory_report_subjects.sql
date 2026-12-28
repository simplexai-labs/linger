-- +goose Up
-- A missing choice keeps report generation in the language of the evidence.
CREATE VIEW memory_source.report_subjects AS
SELECT subject.*, account.generation_language AS report_language
FROM memory_source.another_me_subjects subject
LEFT JOIN public.accounts account ON account.id = subject.represented_human_account_id;

-- +goose Down
DROP VIEW memory_source.report_subjects;
