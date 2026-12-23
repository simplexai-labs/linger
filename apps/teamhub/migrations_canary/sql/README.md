# Canary-Only Experimental SQL Migrations

This directory holds experimental SQL migrations for Linger Canary builds only.
They are tracked in PostgreSQL table `public.goose_db_version_canary`, completely
independent of `apps/teamhub/migrations/` (`public.goose_db_version`).

Rules:

- Never merge this directory or its `.sql` files into `main`.
- Name files sequentially (`00001_<name>.sql`, `00002_<name>.sql`, ...).
- Write idempotent DDL (`IF NOT EXISTS`, `DROP CONSTRAINT IF EXISTS`) so when a
  feature is later promoted to `main` in `apps/teamhub/migrations/`, existing
  Canary databases upgrade cleanly without a reset.
