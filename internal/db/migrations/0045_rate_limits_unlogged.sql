-- +goose Up
-- Every read without a token counts here, and each had to wait for the disk. After a crash of PostgreSQL the
-- counts start over.
alter table rate_limits set unlogged;
