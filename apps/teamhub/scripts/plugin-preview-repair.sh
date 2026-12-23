#!/usr/bin/env bash
# Emit a single transaction for local plugin previews only. Reuse the exact
# skipped Up statements, never change Goose history or production migrations.
set -euo pipefail
cd "$(dirname "$0")/../migrations"

cat <<'SQL'
DO $repair$
DECLARE v bigint;
BEGIN
  PERFORM pg_advisory_xact_lock(hashtext('teamhub_migrations'));
  SELECT max(version_id) INTO v FROM goose_db_version WHERE is_applied;
  IF v NOT BETWEEN 925 AND 939 OR NOT EXISTS (
    SELECT FROM pg_attribute WHERE attrelid='local_computers'::regclass
      AND attname='plugin_inventory' AND NOT attisdropped
  ) THEN RETURN; END IF;
SQL

replay() {
  printf 'IF v >= %s AND (%s) THEN\n' "$1" "$2"
  sed -e '/^-- +goose Down/,$d' -e 's/^SELECT setval(/PERFORM setval(/'  "00$1"_*.sql
  echo 'END IF;'
}

replay 924 "v = 925" # Idempotent avatar remap for the earliest preview.
replay 925 "EXISTS (SELECT FROM pg_constraint WHERE conrelid='paired_phones'::regclass AND conname='paired_phones_check')"
replay 926 "EXISTS (SELECT FROM pg_constraint WHERE conrelid='voice_provider_keys'::regclass AND conname='voice_provider_keys_provider_check' AND strpos(pg_get_constraintdef(oid), 'openai')=0)"
replay 927 "NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='web_search_settings'::regclass AND attname='allow_provider_open' AND NOT attisdropped)"
replay 928 "to_regclass('web_site_authorizations') IS NULL"
replay 929 "to_regclass('web_local_search_preferences') IS NULL"
replay 930 "to_regclass('idx_command_replays_completed_scope_op_created_at') IS NULL"
replay 931 "NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='accounts'::regclass AND attname='generation_language' AND NOT attisdropped)"
replay 932 "NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='personal_profile_revisions'::regclass AND attname='language' AND NOT attisdropped)"
replay 933 "to_regclass('memory_source.meeting_summary_inputs') IS NULL"
replay 934 "NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='proactive_pending_wakes'::regclass AND attname='plan_item_ids' AND NOT attisdropped)"
replay 935 "to_regclass('memory_index.tracking_item_revision_seq') IS NULL"
replay 936 "NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='agent_local_runs'::regclass AND attname='claim_not_before' AND NOT attisdropped)"
echo 'END $repair$;'
