-- +goose Up
-- +goose StatementBegin
create table loves (
  user_id bigint not null references users on delete cascade,
  kind text not null check (kind in ('artists', 'albums', 'tracks')),
  item_id bigint not null,
  loved_at timestamptz not null default now(),
  primary key (user_id, kind, item_id)
);
create index loves_user_time on loves (user_id, kind, loved_at desc, item_id desc);
create index loves_item on loves (kind, item_id);
-- +goose StatementEnd
