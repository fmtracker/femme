-- +goose Up
-- +goose StatementBegin
-- Unix seconds: when the last play that was read ended. The next one began no earlier.
alter table connections add column last_ended bigint;
-- +goose StatementEnd
