-- +goose Up
-- +goose StatementBegin
alter table users drop constraint users_widget_visualizer_check;
alter table users add constraint users_widget_visualizer_check
  check (widget_visualizer in ('bars', 'mirror', 'blocks', 'dots', 'wave', 'rings', 'none'));
-- +goose StatementEnd
