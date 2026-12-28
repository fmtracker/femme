-- +goose Up
-- +goose StatementBegin
-- Finding names by any part of them.
create extension if not exists pg_trgm;

-- The LIKE pattern for keys that contain this text; without its first character, for keys that start with it.
create function contains_key(t text) returns text language sql immutable strict parallel safe as $$
  select '%' || regexp_replace(text_key(t), '([\\%_])', '\\\1', 'g') || '%'
$$;

create index artists_search on artists using gin (name_key gin_trgm_ops);
create index albums_search on albums using gin (title_key gin_trgm_ops);
create index tracks_search on tracks using gin (title_key gin_trgm_ops);
-- +goose StatementEnd
