-- +goose Up
-- +goose StatementBegin
-- Addresses of the cover at Spotify, largest first. They come with the plays of connected accounts.
alter table albums add column spotify_images text[];
-- +goose StatementEnd
