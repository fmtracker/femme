-- +goose Up
-- +goose StatementBegin
-- Tokens of the Last.fm desktop flow, waiting to be approved on the website.
create table lastfm_requests (
  token_hash bytea primary key,
  api_key text not null,
  user_id bigint references users on delete cascade,
  expires_at timestamptz not null
);
create index lastfm_requests_expiry on lastfm_requests (expires_at);
-- +goose StatementEnd
