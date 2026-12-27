-- Accounts at other services, one per service. Tokens are kept only for services whose plays are read,
-- and are of no use without the secret of our app there.
create table connections (
  id bigint generated always as identity primary key,
  user_id bigint not null references users on delete cascade,
  service text not null,
  account_id text not null,
  account_name text not null,
  account_url text,
  -- Whether the profile shows it.
  shown boolean not null default false,
  -- Whether its plays are stored.
  scrobbles boolean not null default false,
  access_token text,
  refresh_token text,
  access_expires_at timestamptz,
  -- The service no longer accepts the tokens, so the user has to connect again.
  expired boolean not null default false,
  -- Unix milliseconds: plays that ended before this are done with.
  read_through bigint not null,
  checked_at timestamptz,
  next_check_at timestamptz not null default now(),
  created_at timestamptz not null default now(),
  unique (user_id, service)
);
create index connections_due on connections (service, next_check_at) where scrobbles and not expired;

-- Services that limited our requests, and until when they get none.
create table service_pauses (
  service text primary key,
  ends_at timestamptz not null
);

-- Users who were sent to a service and are not back yet.
create table connection_requests (
  state_hash bytea primary key,
  user_id bigint not null references users on delete cascade,
  service text not null,
  expires_at timestamptz not null
);

-- Not checked against existing rows, which the old constraint covered.
alter table scrobbles drop constraint scrobbles_source_check;
alter table scrobbles add constraint scrobbles_source_check
  check (source in ('native', 'listenbrainz', 'lastfm', 'import', 'connection')) not valid;
