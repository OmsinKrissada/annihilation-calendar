-- name: ListCalendarEvents :many
SELECT starts_at AS "start", first_seen_at AS first_seen,
       COALESCE(calendar_uid, '')::text AS uid, tentative
FROM annihilation_events
WHERE sqlc.arg(include_predictions)::boolean OR NOT tentative
ORDER BY starts_at;

-- name: IsConfirmed :one
SELECT EXISTS (
    SELECT FROM annihilation_events WHERE starts_at = $1 AND NOT tentative
);

-- name: ConfirmPrediction :execrows
UPDATE annihilation_events
SET starts_at = sqlc.arg(actual), tentative = FALSE, first_seen_at = NOW()
WHERE tentative AND starts_at BETWEEN sqlc.arg(earliest) AND sqlc.arg(latest);

-- name: DeletePrediction :exec
DELETE FROM annihilation_events WHERE tentative;

-- name: InsertConfirmed :exec
INSERT INTO annihilation_events (starts_at)
VALUES ($1) ON CONFLICT (starts_at) DO NOTHING;

-- name: ExpirePrediction :execrows
DELETE FROM annihilation_events WHERE tentative AND starts_at < $1;

-- name: HasPrediction :one
SELECT EXISTS (SELECT FROM annihilation_events WHERE tentative);

-- name: RecentStarts :many
SELECT starts_at FROM annihilation_events WHERE NOT tentative
ORDER BY starts_at DESC LIMIT $1;

-- name: InsertPrediction :exec
INSERT INTO annihilation_events (starts_at, tentative, calendar_uid)
VALUES ($1, TRUE, sqlc.arg(uid)::text);
