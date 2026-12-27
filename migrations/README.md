# Database changes

Goose applies migrations on startup. For each schema change, add a numbered SQL file with a `-- +goose Up` section. Leave applied migrations unchanged.

After editing migrations or [events.sql](../events.sql), run `sqlc generate` from the repository root and commit the generated files in `internal/store`.
