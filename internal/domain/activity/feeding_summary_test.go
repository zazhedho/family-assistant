package domainactivity

import (
	"reflect"
	"testing"
	"time"
)

func TestSummarizeFeedingDay(t *testing.T) {
	const date = "2026-12-03"
	morning := time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC)
	afternoon := morning.Add(6 * time.Hour)
	finished := feed("finished", morning, Details{"volume_ml": 90, "outcome": "finished"})
	reportedExpired := feed("reported", morning, Details{"volume_ml": 90, "outcome": "expired", "expired_ml": 40})
	inferredExpired := feed("inferred", morning, Details{"volume_ml": 90, "outcome": "expired", "expired_ml": 30, "expiry_basis": "inferred_deadline"})
	leftoverOpen := feed("leftover", morning, Details{"volume_ml": 90, "leftover_ml": 40})
	noStatus := feed("no-status", afternoon, Details{"volume_ml": 60})
	legacy := feed("legacy", morning, Details{})
	excessExpired := feed("excess", morning, Details{"volume_ml": 30, "outcome": "expired", "expired_ml": 50})
	leftover := 40
	withLeftover := PendingFeeding{ID: "leftover", OccurredAt: morning.In(wib()), VolumeML: 90, LeftoverML: &leftover}
	withoutLeftover := PendingFeeding{ID: "no-status", OccurredAt: afternoon.In(wib()), VolumeML: 60}

	tests := []struct {
		name     string
		feedings []Activity
		want     FeedingDaySummary
	}{
		{
			name:     "finished",
			feedings: []Activity{finished},
			want:     FeedingDaySummary{Date: date, FeedingCount: 1, PreparedML: 90, DrunkML: 90},
		},
		{
			name:     "reported expired",
			feedings: []Activity{reportedExpired},
			want:     FeedingDaySummary{Date: date, FeedingCount: 1, PreparedML: 90, DrunkML: 50, ExpiredML: 40},
		},
		{
			name:     "inferred expired",
			feedings: []Activity{inferredExpired},
			want:     FeedingDaySummary{Date: date, FeedingCount: 1, PreparedML: 90, DrunkML: 60, InferredExpiredML: 30},
		},
		{
			name:     "leftover open",
			feedings: []Activity{leftoverOpen},
			want:     FeedingDaySummary{Date: date, FeedingCount: 1, PreparedML: 90, DrunkML: 50, PendingML: 40, Pending: []PendingFeeding{withLeftover}},
		},
		{
			name:     "no status",
			feedings: []Activity{noStatus},
			want:     FeedingDaySummary{Date: date, FeedingCount: 1, PreparedML: 60, PendingML: 60, Pending: []PendingFeeding{withoutLeftover}},
		},
		{
			name:     "legacy without volume",
			feedings: []Activity{legacy},
			want:     FeedingDaySummary{Date: date, FeedingCount: 1},
		},
		{
			name:     "expired exceeds volume",
			feedings: []Activity{excessExpired},
			want:     FeedingDaySummary{Date: date, FeedingCount: 1, PreparedML: 30, ExpiredML: 50},
		},
		{
			name:     "mixed day",
			feedings: []Activity{noStatus, reportedExpired, legacy, inferredExpired, finished, leftoverOpen, excessExpired},
			want: FeedingDaySummary{
				Date: date, FeedingCount: 7, PreparedML: 450, DrunkML: 250, ExpiredML: 90, InferredExpiredML: 30, PendingML: 100,
				Pending: []PendingFeeding{withLeftover, withoutLeftover},
			},
		},
		{
			name: "float64 values",
			feedings: []Activity{
				feed("leftover", morning, Details{"volume_ml": float64(90), "leftover_ml": float64(40)}),
				feed("reported", morning, Details{"volume_ml": float64(90), "outcome": "expired", "expired_ml": float64(40)}),
			},
			want: FeedingDaySummary{Date: date, FeedingCount: 2, PreparedML: 180, DrunkML: 100, ExpiredML: 40, PendingML: 40, Pending: []PendingFeeding{withLeftover}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SummarizeFeedingDay(date, tt.feedings); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("summary = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestFeedingDayBounds(t *testing.T) {
	for _, input := range []string{"2026-12-03T23:30:00+07:00", "2026-12-03T16:30:00Z", "2026-12-02T17:30:00Z"} {
		t.Run(input, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, input)
			if err != nil {
				t.Fatal(err)
			}
			from, to, date := FeedingDayBounds(at)
			if got, want := from.Format(time.RFC3339Nano), "2026-12-03T00:00:00+07:00"; got != want {
				t.Errorf("from = %s, want %s", got, want)
			}
			if got, want := to.Format(time.RFC3339Nano), "2026-12-03T23:59:59.999999999+07:00"; got != want {
				t.Errorf("to = %s, want %s", got, want)
			}
			if date != "2026-12-03" {
				t.Errorf("date = %q, want %q", date, "2026-12-03")
			}
		})
	}
}

func TestSummarizeFeedingDayPendingTimesInWIB(t *testing.T) {
	// The bot prints pending times as WIB HH.MM; the database returns UTC.
	at := time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC)
	got := SummarizeFeedingDay("2026-12-03", []Activity{feed("open", at, Details{"volume_ml": 60})})
	if len(got.Pending) != 1 {
		t.Fatalf("pending = %+v", got.Pending)
	}
	if _, offset := got.Pending[0].OccurredAt.Zone(); offset != 7*60*60 || got.Pending[0].OccurredAt.Hour() != 9 || !got.Pending[0].OccurredAt.Equal(at) {
		t.Fatalf("occurred_at = %v, want 09:00 WIB", got.Pending[0].OccurredAt)
	}
}
