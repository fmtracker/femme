-- +goose Up
-- +goose StatementBegin
-- The length and MusicBrainz id of a track came from whoever sent them first. A length that no
-- lookup has seen is only what one player said.
update tracks set duration_ms = null where enrich_state <> 'done';
-- The rest is looked up again. Spread out, so that new tracks get their turn in between.
update tracks t set enrich_state = 'pending', enrich_attempts = 0, enrich_after = now() + x.n * interval '2 seconds'
  from (select id, row_number() over (order by id) as n from tracks where enrich_state = 'done') x where x.id = t.id;
-- +goose StatementEnd
