-- +goose Up
-- +goose StatementBegin
-- 'cover' is the colour of what the user plays or last played, 'week' that of the top albums of the last seven days.
alter table users drop constraint users_accent_check;
alter table users add constraint users_accent_check check (accent in ('banner', 'cover', 'week') or accent ~ '^#[0-9a-f]{6}$');
-- +goose StatementEnd
