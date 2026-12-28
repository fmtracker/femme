-- +goose Up
-- +goose StatementBegin
-- The lookup key of a name: NFC, single spaces, trimmed, lowercased the same way on every machine.
create function text_key(t text) returns text language sql immutable strict parallel safe as $$
  select lower(btrim(regexp_replace(normalize(t, NFC) collate "pg_c_utf8", '\s+', ' ', 'g')) collate "pg_c_utf8")
$$;

-- text_key without punctuation and spaces, for matching against other catalogs.
create function match_key(t text) returns text language sql immutable strict parallel safe as $$
  select coalesce(nullif(regexp_replace(text_key(t) collate "pg_c_utf8", '[^[:alnum:]]+', '', 'g'), ''), text_key(t))
$$;

create table artists (
  id bigint generated always as identity primary key,
  name text not null,
  name_key text not null unique,
  mbid uuid,
  country char(2),
  enrich_state text not null default 'waiting',
  enrich_attempts int not null default 0,
  enrich_after timestamptz not null default now()
);

create table albums (
  id bigint generated always as identity primary key,
  artist_id bigint not null references artists,
  title text not null,
  title_key text not null,
  mbid uuid, -- a MusicBrainz release group
  release_year smallint,
  unique (artist_id, title_key)
);

create table tracks (
  id bigint generated always as identity primary key,
  artist_id bigint not null references artists,
  title text not null,
  title_key text not null,
  mbid uuid,
  duration_ms int,
  release_year smallint,
  enrich_state text not null default 'pending',
  enrich_attempts int not null default 0,
  enrich_after timestamptz not null default now(),
  unique (artist_id, title_key)
);

create index artists_due on artists (enrich_after) where enrich_state in ('pending', 'no_match');
create index tracks_due on tracks (enrich_after) where enrich_state in ('pending', 'no_match');
-- +goose StatementEnd
