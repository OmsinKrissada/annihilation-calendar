package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"sort"
	"time"

	"annihilation-probe/internal/store"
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

// Update confirmed history and the single outstanding forecast atomically.
// Existing confirmed rows keep their original calendar UIDs after migration.
func syncEvents(ctx context.Context, db *sql.DB, schedule *time.Time, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	queries := store.New(tx)

	confirmedStatus := ""
	if schedule != nil {
		known, err := queries.IsConfirmed(ctx, schedule.UTC())
		if err != nil {
			return err
		}
		confirmedStatus = "already-known"
		if !known {
			// An official start within the matching window replaces the guess,
			// preserving its calendar UID and incrementing its ICS sequence.
			n, err := queries.ConfirmPrediction(ctx, store.ConfirmPredictionParams{
				Actual:   schedule.UTC(),
				Earliest: schedule.Add(-predictionWindow),
				Latest:   schedule.Add(predictionWindow),
			})
			if err != nil {
				return err
			}
			confirmedStatus = "prediction-confirmed"
			if n == 0 {
				// A forecast too far from the official time is not the same run.
				if err := queries.DeletePrediction(ctx); err != nil {
					return err
				}
				if err := queries.InsertConfirmed(ctx, schedule.UTC()); err != nil {
					return err
				}
				confirmedStatus = "new"
			}
		}
	}

	// Allow a late confirmation for up to 24 hours after the predicted start.
	expiredCount, err := queries.ExpirePrediction(ctx, now.Add(-predictionWindow))
	if err != nil {
		return err
	}

	pending, err := queries.HasPrediction(ctx)
	if err != nil {
		return err
	}

	var forecast time.Time
	if !pending {
		starts, err := queries.RecentStarts(ctx, historyLimit)
		if err != nil {
			return err
		}
		if next, ok := nextPrediction(starts, now); ok {
			forecast = next
			uid := fmt.Sprintf("annihilation-estimate-%d@wynncraft-probe", next.Unix())
			if err := queries.InsertPrediction(ctx, store.InsertPredictionParams{StartsAt: next, UID: uid}); err != nil {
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
