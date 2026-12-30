-- +goose Up
-- +goose StatementBegin
-- What someone's plays earned them, worked out with their taste. The value is the step reached, such as 365 days.
create table badges (
  user_id bigint not null references users on delete cascade,
  kind text not null,
  value bigint not null,
  artist_id bigint references artists on delete cascade,
  primary key (user_id, kind)
);
-- The kinds shown on the profile in their order. Null for the first ones there are.
alter table users add column badges text[];
-- The badges of the plays there are already.
update users set taste_dirty = true where exists(select 1 from scrobbles s where s.user_id = users.id);
-- +goose StatementEnd
