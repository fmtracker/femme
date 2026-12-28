-- name: ImportsLockUser :exec
select 1 from users where id = $1 for update;

-- name: ImportsCreate :one
insert into imports (user_id, total, ignored)
select @user_id::bigint, @total::int, @ignored::int where (select count(*) from imports i where i.user_id = @user_id::bigint and i.finished_at is null) < @waiting::int returning id;

-- name: ImportsAddPart :exec
insert into import_parts (import_id, seq, entries, data) values ($1, $2, $3, $4);

-- name: ImportsNext :one
select p.id, p.import_id, i.user_id, p.entries, p.attempts, p.data from import_parts p join imports i on i.id = p.import_id
where p.due_at <= now() order by p.seq, p.id limit 1;

-- name: ImportsRetryPart :exec
update import_parts set attempts = attempts + 1, due_at = now() + interval '1 minute' where id = $1;

-- name: ImportsDeletePart :exec
delete from import_parts where id = $1;

-- name: ImportsCount :exec
update imports set accepted = accepted + @accepted::int, duplicates = duplicates + @duplicates::int, ignored = ignored + @ignored::int,
  finished_at = case when not exists(select 1 from import_parts where import_id = @id::bigint) then now() end where imports.id = @id::bigint;
