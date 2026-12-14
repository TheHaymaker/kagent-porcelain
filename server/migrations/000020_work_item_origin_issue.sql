-- +goose Up

-- The Inbox finds the merge request a bot opened for an issue from the
-- issue (P1.21): the merge request's events record the issue its bot
-- branch was made for. Only an addition.
CREATE INDEX work_item_origin_issue_idx ON work_item ((reply_to->>'project'), (reply_to->>'originIssue'), received_at DESC)
    WHERE reply_to ? 'originIssue';

-- +goose Down
DROP INDEX work_item_origin_issue_idx;
