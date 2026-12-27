-- +goose Up
ALTER TABLE annihilation_events
    ADD COLUMN IF NOT EXISTS tentative BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS calendar_uid TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS annihilation_one_tentative
    ON annihilation_events (tentative) WHERE tentative;
