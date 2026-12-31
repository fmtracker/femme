-- +goose Up
-- Whether the background of the profile is blurred behind what is written.
alter table users add column background_blur boolean not null default false;
