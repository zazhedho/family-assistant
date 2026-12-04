package domainactivity

import (
	"sort"
	"time"
)

type FeedingDaySummary struct {
	Date              string           `json:"date"`
	FeedingCount      int              `json:"feeding_count"`
	PreparedML        int              `json:"prepared_ml"`
	DrunkML           int              `json:"drunk_ml"`
	ExpiredML         int              `json:"expired_ml"`
	InferredExpiredML int              `json:"inferred_expired_ml"`
	PendingML         int              `json:"pending_ml"`
	Pending           []PendingFeeding `json:"pending,omitempty"`
}

type PendingFeeding struct {
	ID         string    `json:"id"`
	OccurredAt time.Time `json:"occurred_at"`
	VolumeML   int       `json:"volume_ml"`
	LeftoverML *int      `json:"leftover_ml,omitempty"`
}

// FeedingDayBounds returns the inclusive WIB day containing t.
func FeedingDayBounds(t time.Time) (from, to time.Time, date string) {
	loc := wib()
	year, month, day := t.In(loc).Date()
	from = time.Date(year, month, day, 0, 0, 0, 0, loc)
	return from, from.AddDate(0, 0, 1).Add(-time.Nanosecond), from.Format("2006-01-02")
}

func wib() *time.Location {
	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		loc = time.FixedZone("WIB", 7*60*60)
	}
	return loc
}

// SummarizeFeedingDay totals feedings already selected for the given WIB date.
func SummarizeFeedingDay(date string, feedings []Activity) FeedingDaySummary {
	summary := FeedingDaySummary{Date: date, FeedingCount: len(feedings)}
	for _, feeding := range feedings {
		volume, ok := toInt(feeding.Details["volume_ml"])
		if !ok || volume <= 0 {
			continue
		}
		summary.PreparedML += volume
		switch stringOf(feeding.Details["outcome"]) {
		case OutcomeFinished:
			summary.DrunkML += volume
		case OutcomeExpired:
			expired, _ := toInt(feeding.Details["expired_ml"])
			summary.DrunkML += max(0, volume-expired)
			if stringOf(feeding.Details["expiry_basis"]) == "inferred_deadline" {
				summary.InferredExpiredML += expired
			} else {
				summary.ExpiredML += expired
			}
		default:
			pending := PendingFeeding{ID: feeding.ID, OccurredAt: feeding.OccurredAt.In(wib()), VolumeML: volume}
			if leftover, ok := toInt(feeding.Details["leftover_ml"]); ok {
				pending.LeftoverML = &leftover
				summary.DrunkML += max(0, volume-leftover)
				summary.PendingML += leftover
			} else {
				summary.PendingML += volume
			}
			summary.Pending = append(summary.Pending, pending)
		}
	}
	sort.SliceStable(summary.Pending, func(i, j int) bool {
		return summary.Pending[i].OccurredAt.Before(summary.Pending[j].OccurredAt)
	})
	return summary
}
