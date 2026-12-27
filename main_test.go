package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchSchedule(t *testing.T) {
	cases := []struct {
		name, body, want string
		status           int
		wantErr          bool
	}{
		{"confirmed", `[{"name":"Other event","schedule":null},{"name":"Prelude to Annihilation","schedule":"2026-12-27T09:14:00+00:00"}]`, "2026-12-27T09:14:00Z", 200, false},
		{"not visible", `[{"name":"Prelude to Annihilation","schedule":null}]`, "", 200, false},
		{"missing event", `[{"name":"Other event","schedule":null}]`, "", 200, true},
		{"invalid timestamp", `[{"name":"Prelude to Annihilation","schedule":"invalid"}]`, "", 200, true},
		{"bad JSON", `not json`, "", 200, true},
		{"rate limit", `{}`, "", 429, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer server.Close()
			got, status, err := fetchSchedule(context.Background(), server.Client(), server.URL)
			if status != tc.status || (err != nil) != tc.wantErr {
				t.Fatalf("status=%d err=%v", status, err)
			}
			if tc.wantErr {
				return
			}
			value := ""
			if got != nil {
				value = got.UTC().Format(time.RFC3339)
			}
			if value != tc.want {
				t.Fatalf("got %q, want %q", value, tc.want)
			}
		})
	}
}

func TestRenderCalendar(t *testing.T) {
	zone := time.FixedZone("ICT", 7*60*60)
	event := calendarEvent{
		Start:     time.Date(2026, 12, 27, 16, 14, 0, 0, zone),
		FirstSeen: time.Date(2026, 12, 27, 16, 2, 0, 0, zone),
	}
	got := renderCalendar([]calendarEvent{event})
	for _, line := range []string{
		"BEGIN:VCALENDAR",
		"BEGIN:VEVENT",
		"DTSTART:20261227T091400Z",
		"DTSTAMP:20261227T090200Z",
		"UID:annihilation-",
		"END:VEVENT",
		"END:VCALENDAR",
	} {
		if !strings.Contains(got, line) {
			t.Fatalf("missing %q", line)
		}
	}
	if strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
		t.Fatal("calendar contains a bare LF")
	}
	for _, line := range strings.Split(got, "\r\n") {
		if len(line) > 75 {
			t.Fatalf("line exceeds 75 octets: %q", line)
		}
	}
	if strings.Contains(renderCalendar(nil), "BEGIN:VEVENT") {
		t.Fatal("empty feed unexpectedly contains event")
	}
	if got != renderCalendar([]calendarEvent{event}) {
		t.Fatal("calendar is not stable")
	}
}
