-- +goose Up
-- +goose StatementBegin
-- The colour of a user's profile: null for the site's own, 'banner', or a colour of their choice.
alter table users add column accent text check (accent = 'banner' or accent ~ '^#[0-9a-f]{6}$');
-- The colour that stands out in the image, as whoever sent it worked it out.
alter table profile_images add column color text check (color ~ '^#[0-9a-f]{6}$');
-- +goose StatementEnd
