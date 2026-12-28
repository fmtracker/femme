-- +goose Up
-- +goose StatementBegin
-- Lookups by MusicBrainz id, and play counts per album.
create index artists_mbid on artists (mbid);
create index albums_mbid on albums (mbid);
create index tracks_mbid on tracks (mbid);
create index scrobbles_album on scrobbles (album_id);
-- +goose StatementEnd
