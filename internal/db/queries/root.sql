-- name: RootAdmin :execrows
update users set role = 'owner', is_private = coalesce(private_before, is_private), suspended_at = null, suspended_reason = null, private_before = null where username_key = lower(@name::text);
