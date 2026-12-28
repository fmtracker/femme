-- +goose Up
-- +goose StatementBegin
-- An image is in its row, or in the bucket when the row has none.
alter table covers add column size int, add column digest bytea;
update covers set size = octet_length(image), digest = sha256(image);
alter table covers alter column size set not null, alter column digest set not null, alter column image drop not null;
alter table profile_images add column digest bytea not null, alter column image drop not null;
create index covers_in_row on covers (key) where image is not null;
create index profile_images_in_row on profile_images (key) where image is not null;

-- What the worker deletes from the bucket once its time has come. Triggers fill it, so that no way
-- of losing a row leaves its image behind.
create table unused_objects (
  name text primary key,
  delete_after timestamptz not null default now()
);

create function forget_object() returns trigger language plpgsql as $$
begin
  if old.image is null then
    insert into unused_objects (name) values (tg_argv[0] || old.key) on conflict do nothing;
  end if;
  return null;
end $$;
create trigger covers_deleted after delete on covers for each row execute function forget_object('covers/');
create trigger covers_replaced after update of key on covers for each row when (old.key <> new.key) execute function forget_object('covers/');
create trigger profile_images_deleted after delete on profile_images for each row execute function forget_object('profiles/');
create trigger profile_images_replaced after update of key on profile_images for each row when (old.key <> new.key) execute function forget_object('profiles/');
-- +goose StatementEnd
