-- +goose Up
-- +goose StatementBegin
-- The blocks of a profile in their order, as [{"type": "shelf", "width": "full"}]. Null for the standard ones.
alter table users add column layout jsonb;
-- +goose StatementEnd
