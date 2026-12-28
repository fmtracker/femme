-- +goose Up
-- +goose StatementBegin
-- Charts of the last days, over everyone.
create index scrobbles_time on scrobbles (listened_at);
-- +goose StatementEnd
