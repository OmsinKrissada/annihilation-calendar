package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	_ "github.com/lib/pq"
)

const (
	apiURL       = "https://api.wynncraft.com/v3/map/world-events"
	eventName    = "Prelude to Annihilation"
	pollInterval = 2 * time.Minute
	icsTime      = "20060102T150405Z"
)

type worldEvent struct {
	Name     string     `json:"name"`
	Schedule *time.Time `json:"schedule"`
}

type calendarEvent struct {
	Start     time.Time
	FirstSeen time.Time
}

// Fetch only the official schedule; never predict future events.
func fetchSchedule(ctx context.Context, client *http.Client, url string) (*time.Time, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	const maxBody = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if len(body) > maxBody {
		return nil, resp.StatusCode, fmt.Errorf("response exceeds %d bytes", maxBody)
	}

	var events []worldEvent
	if err := json.Unmarshal(body, &events); err != nil {
		return nil, resp.StatusCode, err
	}
	for _, event := range events {
		if strings.EqualFold(event.Name, eventName) {
			return event.Schedule, resp.StatusCode, nil
		}
	}
	return nil, resp.StatusCode, fmt.Errorf("event %q not found in API response", eventName)
}

func poll(ctx context.Context, client *http.Client, db *sql.DB) {
	started := time.Now()
	schedule, status, err := fetchSchedule(ctx, client, apiURL)
	if err != nil {
		log.Printf("fetch url=%s status=%d elapsed=%s error=%q", apiURL, status, time.Since(started), err)
		return
	}
	if schedule == nil {
		log.Printf("fetch url=%s status=%d elapsed=%s schedule=null", apiURL, status, time.Since(started))
		return
	}

	start := schedule.UTC()
	log.Printf("fetch url=%s status=%d elapsed=%s schedule=%s", apiURL, status, time.Since(started), start.Format(time.RFC3339Nano))

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := db.ExecContext(ctx, `
		INSERT INTO annihilation_events (starts_at)
		VALUES ($1)
		ON CONFLICT (starts_at) DO NOTHING
	`, start)
	if err != nil {
		log.Printf("store start=%s error=%q", start.Format(time.RFC3339Nano), err)
		return
	}
	n, err := result.RowsAffected()
	if err != nil {
		log.Printf("store start=%s error=%q", start.Format(time.RFC3339Nano), err)
		return
	}
	log.Printf("store start=%s inserted=%t", start.Format(time.RFC3339Nano), n == 1)
}

// PostgreSQL retains confirmed events even after their schedules become null.
// No end time is asserted; the API only gives the start.
func renderCalendar(events []calendarEvent) string {
	var b strings.Builder
	fmt.Fprint(&b, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Wynncraft Annihilation Probe//EN\r\nCALSCALE:GREGORIAN\r\nX-WR-CALNAME:Wynncraft Annihilation\r\n")
	for _, e := range events {
		fmt.Fprintf(&b, "BEGIN:VEVENT\r\nUID:annihilation-%d-%09d@wynncraft-probe\r\nDTSTAMP:%s\r\nDTSTART:%s\r\nSUMMARY:Wynncraft - Prelude to Annihilation\r\nEND:VEVENT\r\n",
			e.Start.Unix(), e.Start.Nanosecond(),
			e.FirstSeen.UTC().Format(icsTime), e.Start.UTC().Format(icsTime))
	}
	fmt.Fprint(&b, "END:VCALENDAR\r\n")
	return b.String()
}

func calendarHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		rows, err := db.QueryContext(ctx, `
			SELECT starts_at, first_seen_at
			FROM annihilation_events
			ORDER BY starts_at
		`)
		if err != nil {
			log.Printf("calendar error=%q", err)
			http.Error(w, "Calendar unavailable", http.StatusServiceUnavailable)
			return
		}
		defer rows.Close()

		var events []calendarEvent
		for rows.Next() {
			var e calendarEvent
			if err := rows.Scan(&e.Start, &e.FirstSeen); err != nil {
				log.Printf("calendar error=%q", err)
				http.Error(w, "Calendar unavailable", http.StatusServiceUnavailable)
				return
			}
			events = append(events, e)
		}
		if err := rows.Err(); err != nil {
			log.Printf("calendar error=%q", err)
			http.Error(w, "Calendar unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		w.Header().Set("Content-Disposition", "inline; filename=annihilation.ics")
		w.Header().Set("Cache-Control", "no-cache")
		fmt.Fprint(w, renderCalendar(events))
		log.Printf("calendar method=%s events=%d", r.Method, len(events))
	}
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Fatal("database configuration invalid")
	}
	defer db.Close()
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	_, err = db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS annihilation_events (
			starts_at     TIMESTAMPTZ PRIMARY KEY,
			first_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)
	`)
	cancel()
	if err != nil {
		log.Fatalf("database initialization: %v", err)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	go func() {
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			poll(context.Background(), client, db)
			<-ticker.C
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /annihilation.ics", calendarHandler(db))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			http.Error(w, "Database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	server := &http.Server{
		Addr:              ":8080",
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      15 * time.Second,
	}
	log.Printf("listening on %s; polling %s every %s", server.Addr, apiURL, pollInterval)
	log.Fatal(server.ListenAndServe())
}
