-- Adds the optional tool badge (max 24 chars is enforced by the admin payload
-- validation). Nullable, no default, so it is not a write-affecting column for
-- the managed schema contract and old backends keep working. Idempotent;
-- `go run ./cmd/contentfix --apply` runs the same statement.
ALTER TABLE public.dynamic_tool_items ADD COLUMN IF NOT EXISTS badge text;
