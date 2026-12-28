-- +goose Up
-- +goose StatementBegin
-- Another name of an artist points to the artist everything is stored under. Never a chain.
alter table artists add column redirect_id bigint references artists;
create index artists_redirect on artists (redirect_id) where redirect_id is not null;

-- The name an artist is stored under.
create function artist_name(t text) returns text language sql stable strict parallel safe as $$
  select coalesce((select c.name from artists a join artists c on c.id = a.redirect_id where a.name_key = text_key(t)), t)
$$;

-- Artists that are here under several names already are looked at again.
update artists set enrich_state = 'pending', enrich_after = now()
  where mbid in (select mbid from artists where mbid is not null group by mbid having count(*) > 1);

-- What splitting an artist off again needs. The mark stops it from being joined another time.
alter table artists add column kept_apart boolean not null default false;
-- Plays and loves of an artist before it was joined, by the title they had.
create table joined_plays (
  scrobble_id bigint not null references scrobbles on delete cascade,
  kind text not null check (kind in ('tracks', 'albums')),
  artist_id bigint not null references artists,
  title text not null,
  primary key (scrobble_id, kind)
);
create index joined_plays_artist on joined_plays (artist_id);
create table joined_loves (
  user_id bigint not null references users on delete cascade,
  artist_id bigint not null references artists,
  kind text not null,
  title text not null, -- empty for the artist itself
  loved_at timestamptz not null,
  primary key (artist_id, user_id, kind, title)
);
create index joined_loves_user on joined_loves (user_id);
-- +goose StatementEnd
