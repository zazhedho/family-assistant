package integration

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	domainactivity "family-assistant/internal/domain/activity"
	activityRepo "family-assistant/internal/repositories/activity"
	"family-assistant/utils"

	"gorm.io/gorm"
)

func TestReportFeedingAgainstPostgres(t *testing.T) {
	rawDSN, dsnSet := os.LookupEnv("FAMILY_ASSISTANT_TEST_DATABASE_URL")
	dsn := strings.TrimSpace(rawDSN)
	if !dsnSet {
		t.Skip("FAMILY_ASSISTANT_TEST_DATABASE_URL is not set")
	}
	if dsn == "" {
		t.Fatal("FAMILY_ASSISTANT_TEST_DATABASE_URL must not be empty when set")
	}
	assertSafeTestDSN(t, dsn)

	db := resetIntegrationDatabase(t, dsn)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	e := &feedingEnv{db: db, ctx: context.Background(), repo: &activityRepo.Repository{DB: db}}

	t.Run("clear case attaches leftover to the one open feeding and regenerates the note", e.testClearCase)
	t.Run("legacy feeding with a prose note keeps it after a report", e.testLegacyProse)
	t.Run("1 Nov: two open feedings without a time hint are ambiguous; a time hint picks one", e.testOneNovAmbiguous)
	t.Run("1 Nov literal: 18:26 report with a time hint never lands on 21:30", e.testOneNovLiteral)
	t.Run("3 Nov: leftover on feeding B never copies from feeding A", e.testThreeNov)
	t.Run("soft-deleted, other-kind and other-Space feedings are excluded", e.testExcluded)
	t.Run("none lists the most recent feedings", e.testNoneListsRecent)
	t.Run("cross-Space feeding id returns not found", e.testCrossSpace)
	t.Run("CanMutate false writes nothing", e.testCanMutateFalse)
	t.Run("concurrent reports stay consistent", e.testConcurrentReports)
}

type feedingEnv struct {
	db   *gorm.DB
	ctx  context.Context
	repo *activityRepo.Repository
}

var feedWIB = time.FixedZone("WIB", 7*3600)

func feedAt(day, hour, minute int) time.Time {
	return time.Date(2026, 11, day, hour, minute, 0, 0, feedWIB)
}
func feedIP(v int) *int             { return &v }
func feedTP(v time.Time) *time.Time { return &v }

func (e *feedingEnv) seedFeeding(t *testing.T, f replaceFixture, when time.Time, details domainactivity.Details) *domainactivity.Activity {
	t.Helper()
	a := &domainactivity.Activity{
		SpaceID: f.spaceID, CreatedByMemberID: f.memberID, Kind: "feeding", Subject: "Zeia",
		Details: details, Note: domainactivity.FeedingNote("Zeia", details), OccurredAt: when,
		CreatedAt: when, UpdatedAt: when,
	}
	if err := e.repo.Create(e.ctx, a); err != nil {
		t.Fatalf("seed feeding: %v", err)
	}
	return a
}

func (e *feedingEnv) load(t *testing.T, id string) domainactivity.Activity {
	t.Helper()
	var a domainactivity.Activity
	if err := e.db.Unscoped().Where("id = ?", id).First(&a).Error; err != nil {
		t.Fatalf("load %s: %v", id, err)
	}
	return a
}

func feedLeftover(a domainactivity.Activity) (float64, bool) {
	v, ok := a.Details["leftover_ml"].(float64)
	return v, ok
}

func (e *feedingEnv) assertUntouched(t *testing.T, before *domainactivity.Activity) {
	t.Helper()
	after := e.load(t, before.ID)
	if _, ok := after.Details["leftover_ml"]; ok || after.Note != before.Note || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("feeding %s changed: details=%v note=%q updated_at=%v", before.ID, after.Details, after.Note, after.UpdatedAt)
	}
}

func feedTargetErr(t *testing.T, err error, reason string) *domainactivity.FeedingTargetError {
	t.Helper()
	var te *domainactivity.FeedingTargetError
	if !errors.As(err, &te) || te.Reason != reason {
		t.Fatalf("error = %v, want feeding target %s", err, reason)
	}
	return te
}

func (e *feedingEnv) testClearCase(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-clear")
	closed := e.seedFeeding(t, f, feedAt(5, 10, 0), domainactivity.Details{"volume_ml": 90, "outcome": "finished", "expired_ml": 0})
	open := e.seedFeeding(t, f, feedAt(5, 12, 0), domainactivity.Details{"volume_ml": 90})
	now := feedAt(5, 13, 1)
	res, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{MessageAt: feedAt(5, 13, 0)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(30)}, ReportedAt: feedAt(5, 13, 0), Now: now,
	})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	e.assertClearResult(t, res, open, closed, now)

	again, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{FeedingID: open.ID, MessageAt: feedAt(5, 13, 5)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(30)}, ReportedAt: feedAt(5, 13, 5), Now: feedAt(5, 13, 6),
	})
	if err != nil || again.Changed {
		t.Fatalf("repeat report = %+v, %v; want unchanged", again, err)
	}
	if after := e.load(t, open.ID); !after.UpdatedAt.Equal(now) {
		t.Fatalf("unchanged report wrote updated_at %v", after.UpdatedAt)
	}
}

func (e *feedingEnv) assertClearResult(t *testing.T, res *domainactivity.FeedingReportResult, open, closed *domainactivity.Activity, now time.Time) {
	t.Helper()
	if !res.Changed || res.Activity.ID != open.ID {
		t.Fatalf("result = %+v, want changed on %s", res, open.ID)
	}
	if _, had := res.Previous["leftover_ml"]; had || res.Previous["volume_ml"] == nil {
		t.Fatalf("previous = %v, want the details before the report", res.Previous)
	}
	got := e.load(t, open.ID)
	if v, ok := feedLeftover(got); !ok || v != 30 {
		t.Fatalf("leftover = %v, want 30", got.Details)
	}
	if want := "Feeding Zeia — volume 90 ml; sisa 30 ml"; got.Note != want || res.Activity.Note != want {
		t.Fatalf("note = %q / %q, want %q", got.Note, res.Activity.Note, want)
	}
	if !got.UpdatedAt.Equal(now) {
		t.Fatalf("updated_at = %v, want %v", got.UpdatedAt, now)
	}
	if after := e.load(t, closed.ID); after.Note != closed.Note || !after.UpdatedAt.Equal(closed.UpdatedAt) {
		t.Fatalf("closed feeding touched: %+v", after)
	}
}

func (e *feedingEnv) testLegacyProse(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-legacy")
	id := utils.CreateUUID()
	const prose = "Feeding Baby Zeia — volume 60 ml"
	if err := e.db.Exec(`INSERT INTO space_activities (id, space_id, created_by_member_id, kind, note, occurred_at, created_at, updated_at)
			VALUES (?, ?, ?, 'feeding', ?, ?, ?, ?)`, id, f.spaceID, f.memberID, prose, feedAt(5, 12, 0), feedAt(5, 12, 0), feedAt(5, 12, 0)).Error; err != nil {
		t.Fatal(err)
	}
	now := feedAt(5, 13, 1)
	res, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{FeedingID: id, MessageAt: feedAt(5, 13, 0)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(20)}, ReportedAt: feedAt(5, 13, 0), Now: now,
	})
	if err != nil || !res.Changed {
		t.Fatalf("report = %+v, %v", res, err)
	}
	got := e.load(t, id)
	if got.Note != prose || res.Activity.Note != prose {
		t.Fatalf("note = %q / %q, want prose kept", got.Note, res.Activity.Note)
	}
	if v, ok := feedLeftover(got); !ok || v != 20 || !got.UpdatedAt.Equal(now) {
		t.Fatalf("details = %v updated_at = %v", got.Details, got.UpdatedAt)
	}
}

func (e *feedingEnv) testOneNovAmbiguous(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-1nov")
	// With the 3h open lookback, 18:26 and 21:30 cannot both be default targets,
	// so the ambiguous half uses an earlier feeding still inside the window.
	early := e.seedFeeding(t, f, feedAt(1, 18, 45), domainactivity.Details{"volume_ml": 90})
	late := e.seedFeeding(t, f, feedAt(1, 21, 30), domainactivity.Details{"volume_ml": 120})
	_, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{MessageAt: feedAt(1, 21, 40)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(20)}, ReportedAt: feedAt(1, 21, 40), Now: feedAt(1, 21, 40),
	})
	te := feedTargetErr(t, err, "ambiguous")
	if len(te.Candidates) != 2 {
		t.Fatalf("candidates = %+v", te.Candidates)
	}
	e.assertUntouched(t, early)
	e.assertUntouched(t, late)

	res, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{FeedingTime: feedTP(feedAt(1, 21, 30)), MessageAt: feedAt(1, 21, 41)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(20)}, ReportedAt: feedAt(1, 21, 41), Now: feedAt(1, 21, 41),
	})
	if err != nil || !res.Changed || res.Activity.ID != late.ID {
		t.Fatalf("report 21:30 = %+v, %v", res, err)
	}
	if v, ok := feedLeftover(e.load(t, late.ID)); !ok || v != 20 {
		t.Fatal("21:30 feeding should hold leftover 20")
	}
	e.assertUntouched(t, early)
}

func (e *feedingEnv) testOneNovLiteral(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-1nov-literal")
	early := e.seedFeeding(t, f, feedAt(1, 18, 26), domainactivity.Details{"volume_ml": 90})
	late := e.seedFeeding(t, f, feedAt(1, 21, 30), domainactivity.Details{"volume_ml": 120})
	res, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{FeedingTime: feedTP(feedAt(1, 18, 30)), MessageAt: feedAt(1, 21, 45)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(15)}, ReportedAt: feedAt(1, 21, 45), Now: feedAt(1, 21, 45),
	})
	if err != nil || res.Activity.ID != early.ID {
		t.Fatalf("report 18:26 = %+v, %v", res, err)
	}
	e.assertUntouched(t, late)
}

func (e *feedingEnv) testThreeNov(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-3nov")
	a := e.seedFeeding(t, f, feedAt(3, 9, 0), domainactivity.Details{"volume_ml": 90, "leftover_ml": 20, "leftover_reported_at": feedAt(3, 10, 0).Format(time.RFC3339)})
	b := e.seedFeeding(t, f, feedAt(3, 12, 0), domainactivity.Details{"volume_ml": 100})
	res, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{FeedingTime: feedTP(feedAt(3, 12, 0)), MessageAt: feedAt(3, 13, 0)},
		Report: domainactivity.FeedingReport{Outcome: domainactivity.OutcomeFinished}, ReportedAt: feedAt(3, 13, 0), Now: feedAt(3, 13, 0),
	})
	if err != nil || res.Activity.ID != b.ID {
		t.Fatalf("report B = %+v, %v", res, err)
	}
	gotB := e.load(t, b.ID)
	if _, ok := gotB.Details["leftover_ml"]; ok {
		t.Fatalf("feeding B gained a leftover it was never given: %v", gotB.Details)
	}
	if gotB.Details["outcome"] != domainactivity.OutcomeFinished {
		t.Fatalf("feeding B details = %v", gotB.Details)
	}
	gotA := e.load(t, a.ID)
	if v, ok := feedLeftover(gotA); !ok || v != 20 || gotA.Details["outcome"] != nil {
		t.Fatalf("feeding A changed: %v", gotA.Details)
	}

	res, err = e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{FeedingID: b.ID, MessageAt: feedAt(3, 13, 5)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(45)}, ReportedAt: feedAt(3, 13, 5), Now: feedAt(3, 13, 5),
	})
	if err != nil || !res.Changed {
		t.Fatalf("leftover B = %+v, %v", res, err)
	}
	if v, _ := feedLeftover(e.load(t, b.ID)); v != 45 {
		t.Fatal("feeding B leftover should be 45")
	}
	if v, _ := feedLeftover(e.load(t, a.ID)); v != 20 {
		t.Fatal("feeding A leftover should stay 20")
	}
}

func (e *feedingEnv) testExcluded(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-excl")
	other := seedReplaceFixture(t, e.db, "feed-excl-other")
	deleted := e.seedFeeding(t, f, feedAt(5, 12, 0), domainactivity.Details{"volume_ml": 90})
	if err := e.repo.SoftDelete(e.ctx, f.spaceID, deleted.ID, feedAt(5, 12, 5)); err != nil {
		t.Fatal(err)
	}
	foreign := e.seedFeeding(t, other, feedAt(5, 12, 10), domainactivity.Details{"volume_ml": 90})
	diaper := &domainactivity.Activity{SpaceID: f.spaceID, CreatedByMemberID: f.memberID, Kind: "diaper", OccurredAt: feedAt(5, 12, 20)}
	if err := e.repo.Create(e.ctx, diaper); err != nil {
		t.Fatal(err)
	}
	_, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{MessageAt: feedAt(5, 13, 0)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(10)}, ReportedAt: feedAt(5, 13, 0), Now: feedAt(5, 13, 0),
	})
	te := feedTargetErr(t, err, "none")
	if len(te.Candidates) != 0 {
		t.Fatalf("candidates = %+v, want none", te.Candidates)
	}
	_, err = e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{FeedingID: deleted.ID, MessageAt: feedAt(5, 13, 0)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(10)}, ReportedAt: feedAt(5, 13, 0), Now: feedAt(5, 13, 0),
	})
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("deleted feeding by id error = %v, want not found", err)
	}
	if after := e.load(t, foreign.ID); !after.UpdatedAt.Equal(foreign.UpdatedAt) {
		t.Fatal("foreign feeding touched")
	}
}

func (e *feedingEnv) testNoneListsRecent(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-none")
	for h := 1; h <= 7; h++ {
		e.seedFeeding(t, f, feedAt(4, h, 0), domainactivity.Details{"volume_ml": 60, "outcome": "finished", "expired_ml": 0})
	}
	_, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{MessageAt: feedAt(4, 20, 0)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(10)}, ReportedAt: feedAt(4, 20, 0), Now: feedAt(4, 20, 0),
	})
	te := feedTargetErr(t, err, "none")
	if len(te.Candidates) != 5 || !te.Candidates[0].OccurredAt.Equal(feedAt(4, 7, 0)) {
		t.Fatalf("candidates = %+v, want the 5 most recent", te.Candidates)
	}
}

func (e *feedingEnv) testCrossSpace(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-xspace")
	other := seedReplaceFixture(t, e.db, "feed-xspace-other")
	foreign := e.seedFeeding(t, other, feedAt(5, 12, 0), domainactivity.Details{"volume_ml": 90})
	for _, id := range []string{foreign.ID, utils.CreateUUID(), "not-a-uuid"} {
		_, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
			SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{FeedingID: id, MessageAt: feedAt(5, 13, 0)},
			Report: domainactivity.FeedingReport{LeftoverML: feedIP(10)}, ReportedAt: feedAt(5, 13, 0), Now: feedAt(5, 13, 0),
		})
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("id %q error = %v, want not found", id, err)
		}
	}
	e.assertUntouched(t, foreign)
}

func (e *feedingEnv) testCanMutateFalse(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-forbid")
	open := e.seedFeeding(t, f, feedAt(5, 12, 0), domainactivity.Details{"volume_ml": 90})
	var seen string
	_, err := e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
		SpaceID: f.spaceID, Selector: domainactivity.FeedingSelector{MessageAt: feedAt(5, 13, 0)},
		Report: domainactivity.FeedingReport{LeftoverML: feedIP(10)}, ReportedAt: feedAt(5, 13, 0), Now: feedAt(5, 13, 0),
		CanMutate: func(a *domainactivity.Activity) bool { seen = a.ID; return false },
	})
	if !errors.Is(err, domainactivity.ErrFeedingForbidden) {
		t.Fatalf("error = %v, want forbidden", err)
	}
	if seen != open.ID {
		t.Fatalf("CanMutate saw %q, want %q", seen, open.ID)
	}
	e.assertUntouched(t, open)
}

func (e *feedingEnv) testConcurrentReports(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "feed-race")
	a := e.seedFeeding(t, f, feedAt(5, 9, 0), domainactivity.Details{"volume_ml": 90})
	b := e.seedFeeding(t, f, feedAt(5, 11, 0), domainactivity.Details{"volume_ml": 120})
	report := func(sel domainactivity.FeedingSelector, ml int) (*domainactivity.FeedingReportResult, error) {
		return e.repo.ReportFeeding(e.ctx, domainactivity.FeedingReportRequest{
			SpaceID: f.spaceID, Selector: sel, Report: domainactivity.FeedingReport{LeftoverML: feedIP(ml)},
			ReportedAt: sel.MessageAt, Now: sel.MessageAt,
		})
	}
	for round := 0; round < 10; round++ {
		e.resetRaceFeedings(t, a, b)
		results := make([]*domainactivity.FeedingReportResult, 2)
		errs := make([]error, 2)
		e.raceSameFeeding(t, round, a, report, results, errs)
		e.raceDifferentFeedings(t, round, a, b, report, results, errs)
	}
}

type feedingReportFunc = func(domainactivity.FeedingSelector, int) (*domainactivity.FeedingReportResult, error)

// resetRaceFeedings resets details and the generated note together so the row stays backend-generated.
func (e *feedingEnv) resetRaceFeedings(t *testing.T, a, b *domainactivity.Activity) {
	t.Helper()
	if err := e.db.Exec(`UPDATE space_activities SET details = '{"volume_ml":90}', note = ? WHERE id = ?`, domainactivity.FeedingNote("Zeia", domainactivity.Details{"volume_ml": 90}), a.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Exec(`UPDATE space_activities SET details = '{"volume_ml":120}', note = ? WHERE id = ?`, domainactivity.FeedingNote("Zeia", domainactivity.Details{"volume_ml": 120}), b.ID).Error; err != nil {
		t.Fatal(err)
	}
}

// raceSameFeeding sends the same report twice: exactly one writer sees a change.
func (e *feedingEnv) raceSameFeeding(t *testing.T, round int, a *domainactivity.Activity, report feedingReportFunc, results []*domainactivity.FeedingReportResult, errs []error) {
	t.Helper()
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = report(domainactivity.FeedingSelector{FeedingID: a.ID, MessageAt: feedAt(5, 12, 0)}, 25)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("round %d same feeding: %v", round, err)
		}
	}
	if results[0].Changed == results[1].Changed {
		t.Fatalf("round %d: changed = %v/%v, want exactly one", round, results[0].Changed, results[1].Changed)
	}
	gotA := e.load(t, a.ID)
	if v, _ := feedLeftover(gotA); v != 25 || gotA.Note != domainactivity.FeedingNote("Zeia", gotA.Details) {
		t.Fatalf("round %d: feeding A = %v %q", round, gotA.Details, gotA.Note)
	}
}

// raceDifferentFeedings reports on two feedings in parallel: each lands on its own feeding.
func (e *feedingEnv) raceDifferentFeedings(t *testing.T, round int, a, b *domainactivity.Activity, report feedingReportFunc, results []*domainactivity.FeedingReportResult, errs []error) {
	t.Helper()
	var wg sync.WaitGroup
	sels := []struct {
		sel domainactivity.FeedingSelector
		ml  int
	}{
		{domainactivity.FeedingSelector{FeedingTime: feedTP(feedAt(5, 9, 5)), MessageAt: feedAt(5, 12, 5)}, 40},
		{domainactivity.FeedingSelector{FeedingTime: feedTP(feedAt(5, 11, 5)), MessageAt: feedAt(5, 12, 5)}, 70},
	}
	for i := range sels {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = report(sels[i].sel, sels[i].ml)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("round %d different feedings: %v", round, err)
		}
		want := []string{a.ID, b.ID}[i]
		if results[i].Activity.ID != want {
			t.Fatalf("round %d: report %d landed on %s, want %s", round, i, results[i].Activity.ID, want)
		}
	}
	gotA, gotB := e.load(t, a.ID), e.load(t, b.ID)
	if va, _ := feedLeftover(gotA); va != 40 {
		t.Fatalf("round %d: A details = %v", round, gotA.Details)
	}
	if vb, _ := feedLeftover(gotB); vb != 70 {
		t.Fatalf("round %d: B details = %v", round, gotB.Details)
	}
	if gotA.Note != domainactivity.FeedingNote("Zeia", gotA.Details) || gotB.Note != domainactivity.FeedingNote("Zeia", gotB.Details) {
		t.Fatalf("round %d: notes out of sync: %q %q", round, gotA.Note, gotB.Note)
	}
}

func TestActivityUpdateDetailsPatchAgainstPostgres(t *testing.T) {
	rawDSN, dsnSet := os.LookupEnv("FAMILY_ASSISTANT_TEST_DATABASE_URL")
	dsn := strings.TrimSpace(rawDSN)
	if !dsnSet {
		t.Skip("FAMILY_ASSISTANT_TEST_DATABASE_URL is not set")
	}
	if dsn == "" {
		t.Fatal("FAMILY_ASSISTANT_TEST_DATABASE_URL must not be empty when set")
	}
	assertSafeTestDSN(t, dsn)

	db := resetIntegrationDatabase(t, dsn)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	ctx := context.Background()
	repo := &activityRepo.Repository{DB: db}
	f := seedReplaceFixture(t, db, "details-patch")
	at := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	a := &domainactivity.Activity{
		SpaceID: f.spaceID, CreatedByMemberID: f.memberID, Kind: "feeding", OccurredAt: at,
		Details: domainactivity.Details{"volume_ml": 90, "leftover_ml": 20, `we"ird\key`: "x"},
	}
	if err := repo.Create(ctx, a); err != nil {
		t.Fatal(err)
	}

	subject := " Zeia "
	err = repo.Update(ctx, f.spaceID, a.ID, domainactivity.UpdateFields{
		Subject:      &subject,
		DetailsPatch: domainactivity.Details{"volume_ml": 120, "leftover_ml": nil, `we"ird\key`: nil},
	}, at.Add(time.Minute))
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	got, err := repo.FindByIDInSpace(ctx, f.spaceID, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subject != "Zeia" || len(got.Details) != 1 || got.Details["volume_ml"] != float64(120) {
		t.Fatalf("after patch: subject=%q details=%v", got.Subject, got.Details)
	}

	// Concurrent patches to different keys both survive.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, patch := range []domainactivity.Details{{"leftover_ml": 30}, {"outcome": "expired", "expired_ml": 10}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = repo.Update(ctx, f.spaceID, a.ID, domainactivity.UpdateFields{DetailsPatch: patch}, at.Add(2*time.Minute))
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("concurrent patch: %v", err)
		}
	}
	got, err = repo.FindByIDInSpace(ctx, f.spaceID, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Details["leftover_ml"] != float64(30) || got.Details["outcome"] != "expired" || got.Details["expired_ml"] != float64(10) {
		t.Fatalf("concurrent patches lost a key: %v", got.Details)
	}

	other := seedReplaceFixture(t, db, "details-patch-other")
	if err := repo.Update(ctx, other.spaceID, a.ID, domainactivity.UpdateFields{DetailsPatch: domainactivity.Details{"x": 1}}, at); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("cross-Space update error = %v, want not found", err)
	}
}
