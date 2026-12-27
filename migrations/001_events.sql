-- +goose Up
CREATE TABLE IF NOT EXISTS annihilation_events (
    starts_at     TIMESTAMPTZ PRIMARY KEY,
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
