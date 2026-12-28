-- +goose Up
-- +goose StatementBegin
-- Images users supplied for their own plays of a track. Nobody else's plays show them.
create table covers (
  user_id bigint not null references users on delete cascade,
  track_id bigint not null references tracks on delete cascade,
  -- Names the image in its address: random, so a private user's covers cannot be guessed.
  key text not null unique,
  image bytea not null,
  primary key (user_id, track_id)
);
-- Images are compressed already.
alter table covers alter column image set storage external;
-- +goose StatementEnd
