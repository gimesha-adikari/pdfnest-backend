# Content migration: `contentfix`

Corrects inaccurate or garbled public copy in the database and adds per-tool icons and the V2 badges. It
implements `pdfnest/docs/live-copy-update-plan.md` (snapshot dated 2026-10-12, so live values may differ).

## What it does

`go run ./cmd/contentfix` is an explicit operator command. It is never run at startup.

- **Report only** by default. Pass `--apply` to write. Output starts with the target (`host` and `database`
  only, never credentials) and ends with totals.
- **One transaction**, idempotent, exit code 1 on any error (nothing is committed), 2 for a missing `DATABASE_URL`.
- **Compare-and-set.** A field is changed only if its current value, after trimming and collapsing whitespace,
  equals a known old text from the plan (or from the previous seed). Anything else is logged as
  `differs from known old text, skipped`, so admin hand-edits survive. JSON columns match individual string
  values, and a cell that is not valid JSON is skipped.
- **Guarded phrases** (fields whose old text is unknown): `directly in your browser` -> `online`,
  `entirely editable` -> `image-based`, `never stored permanently` and `automatically removed after processing`
  -> `retained for a period that varies by tool`, `100% Privacy First` -> `How we handle your files`. A field is
  touched only if it contains the phrase; edited JSON is re-validated.
- **Icons**: `icon_name` is set per slug only when empty or exactly `FileText`.
- **Badges**: V2 badges are set only when `badge` is empty (`Scanned PDFs`, `OCR`).
- **V2 titles/descriptions** use compare-and-set. A new title already used by another tool is skipped (titles are unique).
- Never touches slugs/routes, ordering, pricing, billing, capability/policy fields or users. It never creates rows:
  slugs with no row are listed in a `note:` line.
- `--apply` first runs `ALTER TABLE dynamic_tool_items ADD COLUMN IF NOT EXISTS badge text` (same statement as
  `config/migrations/20261202_tool_badge.up.sql`). Report-only mode issues no DDL.

Side effects to know: edited JSON columns are re-encoded compactly with sorted keys, and `updated_at` is set on
changed rows only.

## Schema notes

- `badge` is nullable `text`, no default, so the managed schema contract does not treat it as a write-affecting
  column. Old backends ignore it. **Add the column before deploying the new backend**, otherwise
  `GET /site-content/tools` selects a column that does not exist.
- The `icon_name` model default changed from `FileText` to none. The database default (`'FileText'`) is
  deliberately left alone: the managed contract (`config/managed_schema_contract.json`) pins it, and the code
  now always writes an explicit value on create. Existing rows are unchanged.
- Seeds only fill empty tables (home/about) and **reset and reseed the subscribe page on every startup**
  (`SeedSiteContent`). Tools are not seeded by the backend at all: rows appear only through the admin screen.

## Commands

```bash
# Local verification on a disposable database (what was run)
docker run -d --rm --name platen-toolcontent-test-pg -e POSTGRES_PASSWORD=test -e POSTGRES_DB=toolcontent \
  -p 127.0.0.1:55432:5432 postgres:17-alpine
export TOOLCONTENT_TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55432/toolcontent?sslmode=disable'
go test -p 1 ./internal/content ./internal/contentfix -count=1

# Report only, then apply (secrets stay in the environment; never put them in the command line or the repo)
DATABASE_URL='<redacted>' go run ./cmd/contentfix
DATABASE_URL='<redacted>' go run ./cmd/contentfix --apply
DATABASE_URL='<redacted>' go run ./cmd/contentfix --apply   # re-run: expect updated=0
```

## Production run (2026-12-02)

Target: Railway project `platen-pdf` (production), the Postgres behind `api.platenpdf.com` (the frontend's `.env.RENDER` and
`lib/api.ts` both use that API base). Database name `railway`. The database has no public endpoint, so a temporary TCP proxy was created
on the Postgres service for the run and deleted afterwards (the proxy list was empty again before this note was written).

Commands (credentials are read from the Railway CLI into the process environment by a throwaway script and are never printed or stored):

```bash
railway status                                   # confirm project platen-pdf / production
# temporary TCP proxy on Postgres:5432 created through the Railway connector, then:
#   export DATABASE_URL=postgres://<user>:<redacted>@<proxy-host>:<proxy-port>/railway?sslmode=require
psql ... -c "select count(*) from dynamic_tool_items"   # read-only check (also about/home/subscribe)
DATABASE_URL=<redacted> go run ./cmd/contentfix            # report only
DATABASE_URL=<redacted> go run ./cmd/contentfix --apply    # run 1
DATABASE_URL=<redacted> go run ./cmd/contentfix --apply    # run 2
# proxy deleted; proxy list confirmed empty
```

Findings and results:

- Row counts before: `dynamic_tool_items` 0, `about_page_contents` 1, `home_page_contents` 1, `subscribe_page_contents` 1.
  With no tool rows the live site serves the bundled catalog, so the tool rules did nothing (rows are never created). The tool text
  fixes belong in the frontend bundle; see "Bundle-side fixes" in `pdfnest/docs/live-copy-update-plan.md`.
- Run 1 (`--apply`): added nullable `dynamic_tool_items.badge`, `updated=6`, `skipped=4`.
  Updated: `about.security_description`, `about.stats_json` (the 100% Privacy First stat), `home.feature3_description`,
  `subscribe.security_title`, `subscribe.security_tags`, `subscribe.faqs_json` (the "Are my files stored?" answer).
  Skipped (differs from known old text): `about.hero_title`, `about.hero_description` and two `about.highlights_json` rules, because
  the production About row holds the seed text rather than the 2026-10-12 snapshot text.
- Run 2 (`--apply`): `updated=0`, `already-correct=6`.
- Read-back from the database confirmed the new text in the six fields, `badge` is `text`, nullable, no default, no old claim phrases
  remain in the three site tables, the subscribe FAQ JSON is valid, and subscribe prices are unchanged.

## Deploy order for the new backend

Production runs with `APP_ENV=production` (managed), so startup only validates the schema read-only and never adds columns, and the image
runs `/app/server` with no migrate step. The `badge` column therefore must exist first; on `platen-pdf` it now does. The managed
schema check accepts it (nullable, no default). Nothing else is needed in Railway.
