package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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
			require.Equal(t, tc.status, status)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			value := ""
			if got != nil {
				value = got.UTC().Format(time.RFC3339)
			}
			require.Equal(t, tc.want, value)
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
		require.Contains(t, got, line)
	}
	require.NotContains(t, strings.ReplaceAll(got, "\r\n", ""), "\n")
	for _, line := range strings.Split(got, "\r\n") {
		require.LessOrEqual(t, len(line), 75, "%q", line)
	}
	require.NotContains(t, renderCalendar(nil), "BEGIN:VEVENT")
	require.Equal(t, got, renderCalendar([]calendarEvent{event}))
}
