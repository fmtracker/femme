-- +goose Up
-- +goose StatementBegin
alter table users add column country text check (country ~ '^[A-Z]{2}$');

-- How the profile shows what the user is playing. No colour means that of the cover.
alter table users add column widget_color text check (widget_color = 'accent' or widget_color ~ '^#[0-9a-f]{6}$');
alter table users add column widget_visualizer text not null default 'bars' check (widget_visualizer in ('bars', 'mirror', 'none'));
alter table users add column widget_background text not null default 'moving' check (widget_background in ('moving', 'still', 'none'));
alter table users add column widget_cover boolean not null default true;
alter table users add column widget_client boolean not null default true;
-- Whether only the user sees what they are playing.
alter table users add column widget_hidden boolean not null default false;

alter table users add column is_admin boolean not null default false;
create index users_admins on users (id) where is_admin;
-- +goose StatementEnd
