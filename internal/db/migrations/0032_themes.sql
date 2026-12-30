-- +goose Up
-- +goose StatementBegin
-- How a profile looks, as {"font": "serif", "corners": "round", "texture": "dots", "cards": "glass"}. Null for the standard one.
-- Whose it was is kept until its user changes it.
alter table users add column theme jsonb, add column theme_by bigint references users on delete set null;
-- +goose StatementEnd
