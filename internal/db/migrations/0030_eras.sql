-- +goose Up
-- +goose StatementBegin
-- Named stretches of someone's history. Both days belong to it, and without a last day it goes on.
create table eras (
  id bigint generated always as identity primary key,
  user_id bigint not null references users on delete cascade,
  title text not null,
  note text,
  from_day date not null,
  to_day date check (to_day >= from_day),
  color text check (color ~ '^#[0-9a-f]{6}$'),
  created_at timestamptz not null default now()
);
create index eras_user on eras (user_id, from_day desc);

-- The banner of an era is a picture of its user, of the kind era- and its id.
alter table profile_images drop constraint profile_images_kind_check;
alter table profile_images add constraint profile_images_kind_check check (kind in ('avatar', 'banner') or kind ~ '^era-[0-9]+$');
create function forget_era_banner() returns trigger language plpgsql as $$
begin
  delete from profile_images where user_id = old.user_id and kind = 'era-' || old.id;
  return null;
end $$;
create trigger eras_deleted after delete on eras for each row execute function forget_era_banner();
-- +goose StatementEnd
