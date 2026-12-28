-- name: WorkerLock :one
select pg_try_advisory_lock(72178);

-- name: WorkerUnlock :exec
select pg_advisory_unlock(72178);

-- name: WorkerCheckLock :exec
select 1;
