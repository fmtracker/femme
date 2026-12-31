-- +goose Up
-- What is behind the whole profile is a picture of its user too.
alter table profile_images drop constraint profile_images_kind_check;
alter table profile_images add constraint profile_images_kind_check check (kind in ('avatar', 'banner', 'background') or kind ~ '^era-[0-9]+$');
