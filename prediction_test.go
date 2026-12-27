package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestEstimatePeriod(t *testing.T) {
	base := time.Date(2026, 12, 27, 9, 14, 0, 0, time.UTC)
	tests := []struct {
		name    string
		offsets []time.Duration
		want    time.Duration
	}{
		{"one confirmation", []time.Duration{0}, 72 * time.Hour},
		{"median", []time.Duration{0, -70 * time.Hour, -144 * time.Hour, -216 * time.Hour}, 72 * time.Hour},
		{"even median", []time.Duration{0, -70 * time.Hour, -144 * time.Hour}, 72 * time.Hour},
		{"missed cycle", []time.Duration{0, -144 * time.Hour, -217 * time.Hour}, 73 * time.Hour},
		{"short reschedule and missed cycle", []time.Duration{0, -2 * time.Hour, -146 * time.Hour}, 72 * time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var starts []time.Time
			for _, offset := range tc.offsets {
				starts = append(starts, base.Add(offset))
			}
			require.Equal(t, tc.want, estimatePeriod(starts))
		})
	}
}

func TestNextPrediction(t *testing.T) {
	base := time.Date(2026, 12, 27, 9, 14, 0, 0, time.UTC)
	_, ok := nextPrediction(nil, base)
	require.False(t, ok)
	next, ok := nextPrediction([]time.Time{base}, base)
	require.True(t, ok)
	require.Equal(t, base.Add(72*time.Hour), next)
	next, ok = nextPrediction([]time.Time{base}, base.Add(169*time.Hour))
	require.True(t, ok)
	require.Equal(t, base.Add(216*time.Hour), next)
}

func TestPredictionCalendar(t *testing.T) {
	start := time.Date(2026, 12, 27, 9, 14, 0, 0, time.UTC)
	event := calendarEvent{Start: start, FirstSeen: start.Add(-time.Hour), UID: "test-estimate@wynncraft-probe", Tentative: true}
	predicted := renderCalendar([]calendarEvent{event})
	event.Tentative = false
	event.Start = start.Add(2 * time.Hour)
	event.FirstSeen = start.Add(time.Hour)
	confirmed := renderCalendar([]calendarEvent{event})
	for _, value := range []string{"STATUS:TENTATIVE", "SEQUENCE:0", "SUMMARY:Prelude to Annihilation - Wynncraft (Predicted)", "DTSTART:20261227T091400Z", "UID:" + event.UID} {
		require.Contains(t, predicted, value)
	}
	for _, value := range []string{"STATUS:CONFIRMED", "SEQUENCE:1", "SUMMARY:Prelude to Annihilation - Wynncraft", "DTSTART:20261227T111400Z", "UID:" + event.UID} {
		require.Contains(t, confirmed, value)
	}
	require.NotContains(t, confirmed, "(Predicted)")
}

// Run with TEST_DATABASE_URL pointing to a PostgreSQL database where the test
// user can create a temporary schema. Never points at DATABASE_URL by default.
func TestPredictionPostgres(t *testing.T) {
	t.Run("fresh", func(t *testing.T) { testPredictionPostgres(t, false) })
	t.Run("upgrade", func(t *testing.T) { testPredictionPostgres(t, true) })
}

func testPredictionPostgres(t *testing.T, legacy bool) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	schema := fmt.Sprintf("probe_test_%d", time.Now().UnixNano())
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	exec("CREATE SCHEMA " + schema)
	defer db.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	exec("SET search_path TO " + schema)

	if legacy {
		// Simulate an existing installation created by the original probe.
		exec(`CREATE TABLE annihilation_events (
		starts_at TIMESTAMPTZ PRIMARY KEY,
		first_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`)
	} else {
		require.NoError(t, initDB(ctx, db))
	}
	base := time.Date(2026, 12, 27, 9, 14, 0, 0, time.UTC)
	exec("INSERT INTO annihilation_events (starts_at) VALUES ($1)", base)
	for i := 0; i < 2; i++ {
		require.NoError(t, initDB(ctx, db))
	}

	sync := func(schedule *time.Time, now time.Time) {
		t.Helper()
		require.NoError(t, syncEvents(ctx, db, schedule, now))
	}
	pending := func() (time.Time, string) {
		t.Helper()
		var start time.Time
		var uid string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT starts_at, calendar_uid FROM annihilation_events WHERE tentative").Scan(&start, &uid))
		return start, uid
	}
	count := func(wantConfirmed, wantTentative int) {
		t.Helper()
		var c, p int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FILTER (WHERE NOT tentative), COUNT(*) FILTER (WHERE tentative) FROM annihilation_events").Scan(&c, &p))
		require.Equal(t, wantConfirmed, c)
		require.Equal(t, wantTentative, p)
	}
	mux := routes(db)
	feed := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w.Body.String()
	}

	sync(nil, base.Add(time.Hour))
	count(1, 1)
	first, uid := pending()
	require.NotEmpty(t, uid)
	require.Equal(t, base.Add(72*time.Hour), first.UTC())
	before := feed("/annihilation.ics")
	originalUID := fmt.Sprintf("UID:annihilation-%d-%09d@wynncraft-probe", base.Unix(), base.Nanosecond())
	require.Contains(t, before, originalUID)
	require.Contains(t, before, "UID:"+uid)
	require.Contains(t, before, "STATUS:TENTATIVE")

	confirmed := feed("/annihilation-confirmed.ics")
	require.Contains(t, confirmed, originalUID)
	require.NotContains(t, confirmed, "UID:"+uid)
	require.NotContains(t, confirmed, "STATUS:TENTATIVE")

	// Repeated empty polls and repeated confirmed schedules are idempotent.
	sync(nil, base.Add(2*time.Hour))
	actual := first.Add(2 * time.Hour)
	sync(&actual, actual.Add(-10*time.Minute))
	sync(&actual, actual.Add(-8*time.Minute))
	count(2, 1)
	var linkedUID string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT calendar_uid FROM annihilation_events WHERE starts_at = $1 AND NOT tentative", actual).Scan(&linkedUID))
	require.Equal(t, uid, linkedUID)
	second, secondUID := pending()
	require.Equal(t, actual.Add(74*time.Hour).UTC(), second.UTC())
	require.NotEqual(t, uid, secondUID)
	after := feed("/annihilation.ics")
	require.Equal(t, 1, strings.Count(after, "UID:"+uid+"\r\n"))
	require.Contains(t, after, "SEQUENCE:1\r\nSTATUS:CONFIRMED")

	confirmed = feed("/annihilation-confirmed.ics")
	require.Contains(t, confirmed, "UID:"+uid)
	require.Equal(t, 2, strings.Count(confirmed, "STATUS:CONFIRMED"))
	require.NotContains(t, confirmed, "STATUS:TENTATIVE")

	// A missed estimate is discarded and never counted as confirmed history.
	sync(nil, second.Add(25*time.Hour))
	count(2, 1)
	third, thirdUID := pending()
	require.Equal(t, second.Add(74*time.Hour).UTC(), third.UTC())
	require.NotEqual(t, secondUID, thirdUID)

	// A distant official start supersedes rather than reuses the guess.
	distant := third.Add(30 * time.Hour)
	sync(&distant, distant.Add(-10*time.Minute))
	count(3, 1)
	var distantUID sql.NullString
	require.NoError(t, db.QueryRowContext(ctx, "SELECT calendar_uid FROM annihilation_events WHERE starts_at = $1", distant).Scan(&distantUID))
	require.False(t, distantUID.Valid)
}
