-- +goose Up
-- +goose StatementBegin
-- Third-party apps. The client id is the public API key; no app has a secret.
create table apps (
  id bigint generated always as identity primary key,
  owner_id bigint not null references users on delete cascade,
  name text not null,
  client_id text not null unique,
  -- Newline separated; a URI holds no whitespace.
  redirect_uris text not null,
  created_at timestamptz not null default now()
);
create index apps_owner on apps (owner_id);

alter table tokens drop constraint tokens_kind_check;
alter table tokens add column app_id bigint references apps on delete cascade;
alter table tokens add column scope text;
alter table tokens add constraint tokens_kind_check check (kind in ('session', 'api', 'lastfm', 'app'));
alter table tokens add constraint tokens_app_check check ((kind = 'app') = (app_id is not null and scope is not null));
create index tokens_app on tokens (app_id) where app_id is not null;

create table oauth_codes (
  code_hash bytea primary key,
  app_id bigint not null references apps on delete cascade,
  user_id bigint not null references users on delete cascade,
  redirect_uri text not null,
  code_challenge text not null,
  scope text not null,
  expires_at timestamptz not null
);
create index oauth_codes_expiry on oauth_codes (expires_at);

create table oauth_devices (
  device_code_hash bytea primary key,
  user_code text not null unique,
  app_id bigint not null references apps on delete cascade,
  scope text not null,
  -- Null until the user answers.
  user_id bigint references users on delete cascade,
  denied boolean not null default false,
  polled_at timestamptz,
  expires_at timestamptz not null
);
create index oauth_devices_expiry on oauth_devices (expires_at);
-- +goose StatementEnd
