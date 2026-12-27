package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"sort"
	"time"
)

const (
	defaultPeriod    = 72 * time.Hour
	predictionWindow = 24 * time.Hour
	historyLimit     = 9
)

// Only use plausible single-cycle gaps, so downtime or a reschedule does not
// easily distort the estimated cadence. The newest starts come first.
func estimatePeriod(starts []time.Time) time.Duration {
	var gaps []time.Duration
	for i := 1; i < len(starts); i++ {
		gap := starts[i-1].Sub(starts[i])
		if gap >= defaultPeriod-predictionWindow && gap <= defaultPeriod+predictionWindow {
			gaps = append(gaps, gap)
		}
	}
	if len(gaps) == 0 {
		return defaultPeriod
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	middle := len(gaps) / 2
	period := gaps[middle]
	if len(gaps)%2 == 0 {
		period = (gaps[middle-1] + gaps[middle]) / 2
	}
	return period.Round(time.Minute)
}

func nextPrediction(starts []time.Time, now time.Time) (time.Time, bool) {
	if len(starts) == 0 {
		return time.Time{}, false
	}
	period := estimatePeriod(starts)
	next := starts[0].UTC().Truncate(time.Minute).Add(period)
	if !next.After(now) {
		// Move beyond missed cycles without feeding guesses back into history.
		next = next.Add((now.Sub(next)/period + 1) * period)
	}
	return next, true
}

func initDB(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS annihilation_events (
			starts_at     TIMESTAMPTZ PRIMARY KEY,
			first_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);
		ALTER TABLE annihilation_events
			ADD COLUMN IF NOT EXISTS tentative BOOLEAN NOT NULL DEFAULT FALSE,
			ADD COLUMN IF NOT EXISTS calendar_uid TEXT;
		CREATE UNIQUE INDEX IF NOT EXISTS annihilation_one_tentative
			ON annihilation_events (tentative) WHERE tentative;
	`)
	return err
}

// Update confirmed history and the single outstanding forecast atomically.
// Existing confirmed rows keep their original calendar UIDs after migration.
func syncEvents(ctx context.Context, db *sql.DB, schedule *time.Time, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	confirmedStatus := ""
	if schedule != nil {
		var known bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM annihilation_events
				WHERE starts_at = $1 AND NOT tentative)
		`, schedule.UTC()).Scan(&known); err != nil {
			return err
		}
		confirmedStatus = "already-known"
		if !known {
			// An official start within the matching window replaces the guess,
			// preserving its calendar UID and incrementing its ICS sequence.
			result, err := tx.ExecContext(ctx, `
				UPDATE annihilation_events
				SET starts_at = $1, tentative = FALSE, first_seen_at = NOW()
				WHERE tentative AND starts_at BETWEEN $2 AND $3
			`, schedule.UTC(), schedule.Add(-predictionWindow), schedule.Add(predictionWindow))
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			confirmedStatus = "prediction-confirmed"
			if n == 0 {
				// A forecast too far from the official time is not the same run.
				if _, err := tx.ExecContext(ctx, `DELETE FROM annihilation_events WHERE tentative`); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO annihilation_events (starts_at)
					VALUES ($1) ON CONFLICT (starts_at) DO NOTHING
				`, schedule.UTC()); err != nil {
					return err
				}
				confirmedStatus = "new"
			}
		}
	}

	// Allow a late confirmation for up to 24 hours after the predicted start.
	expired, err := tx.ExecContext(ctx, `
		DELETE FROM annihilation_events WHERE tentative AND starts_at < $1
	`, now.Add(-predictionWindow))
	if err != nil {
		return err
	}
	expiredCount, err := expired.RowsAffected()
	if err != nil {
		return err
	}

	var pending bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM annihilation_events WHERE tentative)
	`).Scan(&pending); err != nil {
		return err
	}

	var forecast time.Time
	if !pending {
		rows, err := tx.QueryContext(ctx, `
			SELECT starts_at FROM annihilation_events WHERE NOT tentative
			ORDER BY starts_at DESC LIMIT $1
		`, historyLimit)
		if err != nil {
			return err
		}
		var starts []time.Time
		for rows.Next() {
			var start time.Time
			if err := rows.Scan(&start); err != nil {
				rows.Close()
				return err
			}
			starts = append(starts, start)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if next, ok := nextPrediction(starts, now); ok {
			forecast = next
			uid := fmt.Sprintf("annihilation-estimate-%d@wynncraft-probe", next.Unix())
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO annihilation_events (starts_at, tentative, calendar_uid)
				VALUES ($1, TRUE, $2)
			`, next, uid); err != nil {
				return err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	if schedule != nil {
		log.Printf("store start=%s status=%s", schedule.UTC().Format(time.RFC3339Nano), confirmedStatus)
	}
	if expiredCount > 0 {
		log.Printf("prediction expired")
	}
	if !forecast.IsZero() {
		log.Printf("prediction start=%s status=tentative", forecast.Format(time.RFC3339))
	}
	return nil
}
