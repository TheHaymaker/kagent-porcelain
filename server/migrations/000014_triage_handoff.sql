-- +goose Up

-- Triage hands an item to another bot once, with a one-line reason, and
-- posts that reason on the issue (ADR 0020 section 8, ADR 0021 decisions
-- 12 and 15). handoff_comments turns those comments off for one
-- integration; on by default.
ALTER TABLE integration ADD COLUMN handoff_comments BOOLEAN NOT NULL DEFAULT true;

-- "Only issues with these labels" (ADR 0021 decision 17), set by the
-- crew's maintainers. An issue with none of them is stored but not routed.
-- Empty: every issue is routed.
ALTER TABLE integration ADD COLUMN label_filter TEXT[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE integration DROP COLUMN label_filter;
ALTER TABLE integration DROP COLUMN handoff_comments;
