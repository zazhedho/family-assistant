package serviceactivity

import (
	"context"
	"errors"
	"testing"
	"time"

	domainactivity "family-assistant/internal/domain/activity"
	"family-assistant/internal/dto"
	serviceauthorization "family-assistant/internal/services/authorization"
)

func TestUpdateFeedingTimeShiftLimit(t *testing.T) {
	feedingKind := "feeding"
	wib := time.FixedZone("WIB", 7*60*60)
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, wib) }
	for _, c := range []struct {
		name      string
		kind      string
		newKind   *string
		from, to  time.Time
		wantError bool
	}{
		{"across midnight by minutes", "feeding", nil, at(9, 23, 55), at(10, 0, 5), false},
		{"back across midnight by minutes", "feeding", nil, at(10, 0, 5), at(9, 23, 55), false},
		{"exactly the limit", "feeding", nil, at(10, 10, 0), at(9, 22, 0), false},
		{"a minute over the limit", "feeding", nil, at(10, 10, 0), at(9, 21, 59), true},
		{"previous evening to next morning", "feeding", nil, at(9, 17, 18), at(10, 10, 41), true},
		{"next morning back to previous evening", "feeding", nil, at(10, 10, 41), at(9, 17, 18), true},
		{"other kinds are unrestricted", "diaper", nil, at(9, 17, 18), at(10, 10, 41), false},
		{"stored kind in another case is still a feeding", "Feeding", nil, at(9, 17, 18), at(10, 10, 41), true},
		{"becoming a feeding does not skip the limit", "diaper", &feedingKind, at(9, 17, 18), at(10, 10, 41), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, spaces, audit := ownerSetup(&domainactivity.Activity{
				ID: "activity-1", SpaceID: testSpace, CreatedByMemberID: "member-1", Kind: c.kind, Note: "x", OccurredAt: c.from,
				Details: domainactivity.Details{"volume_ml": float64(60)},
			})
			to := c.to
			_, err := activityService(repo, spaces, audit).Update(context.Background(), ownerActor("activities:update"), testSpace, "activity-1", dto.ActivityUpdateInput{OccurredAt: &to, Kind: c.newKind})
			var validation *serviceauthorization.ValidationError
			switch {
			case c.wantError && (!errors.As(err, &validation) || validation.Field != "occurred_at" || repo.updated):
				t.Fatalf("error = %v updated = %v, want an occurred_at validation error and no write", err, repo.updated)
			case !c.wantError && (err != nil || !repo.updated):
				t.Fatalf("error = %v updated = %v, want the shift applied", err, repo.updated)
			}
		})
	}
}
