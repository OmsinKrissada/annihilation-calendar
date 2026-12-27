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
			if got := estimatePeriod(starts); got != tc.want {
				t.Fatalf("period = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestNextPrediction(t *testing.T) {
	base := time.Date(2026, 12, 27, 9, 14, 0, 0, time.UTC)
	if _, ok := nextPrediction(nil, base); ok {
		t.Fatal("forecast without confirmed history")
	}
	if next, ok := nextPrediction([]time.Time{base}, base); !ok || !next.Equal(base.Add(72*time.Hour)) {
		t.Fatalf("first forecast = %s", next)
	}
	if next, ok := nextPrediction([]time.Time{base}, base.Add(169*time.Hour)); !ok || !next.Equal(base.Add(216*time.Hour)) {
		t.Fatalf("forecast after missed cycles = %s", next)
	}
}

func TestPredictionCalendar(t *testing.T) {
	start := time.Date(2026, 12, 27, 9, 14, 0, 0, time.UTC)
	event := calendarEvent{Start: start, FirstSeen: start.Add(-time.Hour), UID: "test-estimate@wynncraft-probe", Tentative: true}
	predicted := renderCalendar([]calendarEvent{event})
	event.Tentative = false
	event.Start = start.Add(2 * time.Hour)
	event.FirstSeen = start.Add(time.Hour)
	confirmed := renderCalendar([]calendarEvent{event})
	for _, value := range []string{"STATUS:TENTATIVE", "SEQUENCE:0", "SUMMARY:Wynncraft - Prelude to Annihilation (Predicted)", "DTSTART:20261227T091400Z", "UID:" + event.UID} {
		if !strings.Contains(predicted, value) {
			t.Fatalf("predicted VEVENT lacks %q", value)
		}
	}
	for _, value := range []string{"STATUS:CONFIRMED", "SEQUENCE:1", "DTSTART:20261227T111400Z", "UID:" + event.UID} {
		if !strings.Contains(confirmed, value) {
			t.Fatalf("confirmed VEVENT lacks %q", value)
		}
	}
	if strings.Contains(confirmed, "(Predicted)") {
		t.Fatal("confirmed event remains labeled predicted")
	}
}

// Run with TEST_DATABASE_URL pointing to a PostgreSQL database where the test
// user can create a temporary schema. Never points at DATABASE_URL by default.
func TestPredictionPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	schema := fmt.Sprintf("probe_test_%d", time.Now().UnixNano())
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer db.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	exec("SET search_path TO " + schema)

	// Simulate an existing installation created by the original probe.
	exec(`CREATE TABLE annihilation_events (
		starts_at TIMESTAMPTZ PRIMARY KEY,
		first_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`)
	base := time.Date(2026, 12, 27, 9, 14, 0, 0, time.UTC)
	exec("INSERT INTO annihilation_events (starts_at) VALUES ($1)", base)
	for i := 0; i < 2; i++ {
		if err := initDB(ctx, db); err != nil {
			t.Fatal(err)
		}
	}

	sync := func(schedule *time.Time, now time.Time) {
		t.Helper()
		if err := syncEvents(ctx, db, schedule, now); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() (time.Time, string) {
		t.Helper()
		var start time.Time
		var uid string
		if err := db.QueryRowContext(ctx, "SELECT starts_at, calendar_uid FROM annihilation_events WHERE tentative").Scan(&start, &uid); err != nil {
			t.Fatal(err)
		}
		return start, uid
	}
	count := func(wantConfirmed, wantTentative int) {
		t.Helper()
		var c, p int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FILTER (WHERE NOT tentative), COUNT(*) FILTER (WHERE tentative) FROM annihilation_events").Scan(&c, &p); err != nil {
			t.Fatal(err)
		}
		if c != wantConfirmed || p != wantTentative {
			t.Fatalf("counts confirmed=%d tentative=%d; want %d and %d", c, p, wantConfirmed, wantTentative)
		}
	}
	feed := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		calendarHandler(db)(w, httptest.NewRequest("GET", "/annihilation.ics", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("calendar status %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}

	sync(nil, base.Add(time.Hour))
	count(1, 1)
	first, uid := pending()
	if uid == "" || !first.Equal(base.Add(72*time.Hour)) {
		t.Fatalf("unexpected first forecast: %s %q", first, uid)
	}
	before := feed()
	originalUID := fmt.Sprintf("UID:annihilation-%d-%09d@wynncraft-probe", base.Unix(), base.Nanosecond())
	if !strings.Contains(before, originalUID) || !strings.Contains(before, "UID:"+uid) || !strings.Contains(before, "STATUS:TENTATIVE") {
		t.Fatalf("unexpected migrated feed: %s", before)
	}

	// Repeated empty polls and repeated confirmed schedules are idempotent.
	sync(nil, base.Add(2*time.Hour))
	actual := first.Add(2 * time.Hour)
	sync(&actual, actual.Add(-10*time.Minute))
	sync(&actual, actual.Add(-8*time.Minute))
	count(2, 1)
	var linkedUID string
	if err := db.QueryRowContext(ctx, "SELECT calendar_uid FROM annihilation_events WHERE starts_at = $1 AND NOT tentative", actual).Scan(&linkedUID); err != nil {
		t.Fatal(err)
	}
	if linkedUID != uid {
		t.Fatalf("confirmation changed UID: %q != %q", linkedUID, uid)
	}
	second, secondUID := pending()
	if !second.Equal(actual.Add(74*time.Hour)) || secondUID == uid {
		t.Fatalf("next forecast did not learn new period: %s %q", second, secondUID)
	}
	after := feed()
	if strings.Count(after, "UID:"+uid+"\r\n") != 1 || !strings.Contains(after, "SEQUENCE:1\r\nSTATUS:CONFIRMED") {
		t.Fatalf("confirmed event missing or duplicated: %s", after)
	}

	// A missed estimate is discarded and never counted as confirmed history.
	sync(nil, second.Add(25*time.Hour))
	count(2, 1)
	third, thirdUID := pending()
	if !third.Equal(second.Add(74*time.Hour)) || thirdUID == secondUID {
		t.Fatalf("missed forecast did not roll forward: %s", third)
	}

	// A distant official start supersedes rather than reuses the guess.
	distant := third.Add(30 * time.Hour)
	sync(&distant, distant.Add(-10*time.Minute))
	count(3, 1)
	var distantUID sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT calendar_uid FROM annihilation_events WHERE starts_at = $1", distant).Scan(&distantUID); err != nil {
		t.Fatal(err)
	}
	if distantUID.Valid {
		t.Fatalf("distant start reused forecast UID %q", distantUID.String)
	}
}
