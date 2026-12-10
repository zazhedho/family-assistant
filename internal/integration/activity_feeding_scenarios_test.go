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
	domainidentity "family-assistant/internal/domain/identity"
	"family-assistant/internal/dto"
	interfaceactivity "family-assistant/internal/interfaces/activity"
	activityRepo "family-assistant/internal/repositories/activity"
	spaceRepo "family-assistant/internal/repositories/space"
	activityService "family-assistant/internal/services/activity"
	"family-assistant/internal/services/authorization"
	"family-assistant/utils"

	"gorm.io/gorm"
)

type scenarioActor struct {
	actor    domainidentity.ActorContext
	memberID string
}

type scenarioSpace struct {
	id      string
	owner   scenarioActor
	member  scenarioActor
	viewer  scenarioActor
	outside scenarioActor
}

func TestFeedingLeftoverScenarios(t *testing.T) {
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

	e := &scenarioEnv{
		db:   db,
		ctx:  context.Background(),
		svc:  activityService.NewService(activityRepo.NewRepository(db), spaceRepo.NewRepository(db), authorization.NewAuthorizer(), nil),
		repo: &activityRepo.Repository{DB: db},
	}

	t.Run("a: 1 Nov ambiguous report is refused then resolved by id or time", e.scenarioA)
	t.Run("b: 3 Nov leftover then expired and SQL consumed aggregate", e.scenarioB)
	t.Run("c: stale client feeding with a note and no details", e.scenarioC)
	t.Run("d: update cannot set reported keys or turn a leftover record into a feeding", e.scenarioD)
	t.Run("e: create with leftover in one call", e.scenarioE)
	t.Run("f: authorization", e.scenarioF)
	t.Run("h: legacy prose feeding keeps its note through report and updates", e.scenarioH)
	t.Run("i: backend-generated feeding note follows report and update", e.scenarioI)
	t.Run("j: a leftover-only report reopens a finished feeding", e.scenarioJ)
	t.Run("k: create without subject stores NULL", e.scenarioK)
	t.Run("l: racing updates never forge a feeding report", e.scenarioL)
	t.Run("m: oversized ml and numbers are refused on every path", e.scenarioM)
	t.Run("g: kind alias is stored canonically and found by filter", e.scenarioG)
}

func feedSP(v string) *string { return &v }

type scenarioEnv struct {
	db   *gorm.DB
	ctx  context.Context
	svc  interfaceactivity.ServiceActivityInterface
	repo *activityRepo.Repository
}

func (e *scenarioEnv) newSpace(t *testing.T, label string) scenarioSpace {
	t.Helper()
	spaceID := utils.CreateUUID()
	ownerUser := utils.CreateUUID()
	if err := e.db.Exec(`INSERT INTO users (id, name, email, password) VALUES (?, ?, ?, '')`, ownerUser, "Owner "+label, label+"-owner@scenario.example.test").Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Exec(`INSERT INTO spaces (id, name, type, category, created_by_user_id) VALUES (?, ?, 'SHARED', 'family', ?)`, spaceID, "Space "+label, ownerUser).Error; err != nil {
		t.Fatal(err)
	}
	s := scenarioSpace{id: spaceID}
	join := func(role, userID string) scenarioActor {
		if userID == "" {
			userID = utils.CreateUUID()
			if err := e.db.Exec(`INSERT INTO users (id, name, email, password) VALUES (?, ?, ?, '')`, userID, role+" "+label, label+"-"+role+"@scenario.example.test").Error; err != nil {
				t.Fatal(err)
			}
		}
		memberID := utils.CreateUUID()
		if err := e.db.Exec(`INSERT INTO space_members (id, space_id, user_id, role_id) SELECT ?, ?, ?, id FROM roles WHERE name = ? AND deleted_at IS NULL`, memberID, spaceID, userID, role).Error; err != nil {
			t.Fatal(err)
		}
		return scenarioActor{memberID: memberID, actor: actorFor(t, e.db, spaceID, userID, memberID, role)}
	}
	s.owner = join("space_owner", ownerUser)
	s.member = join("space_member", "")
	s.viewer = join("space_viewer", "")
	// A user who is not a member of the Space but holds a space_member role elsewhere.
	outsideUser := utils.CreateUUID()
	if err := e.db.Exec(`INSERT INTO users (id, name, email, password) VALUES (?, ?, ?, '')`, outsideUser, "Outside "+label, label+"-outside@scenario.example.test").Error; err != nil {
		t.Fatal(err)
	}
	s.outside = scenarioActor{memberID: utils.CreateUUID(), actor: actorFor(t, e.db, spaceID, outsideUser, "", "space_member")}
	s.outside.actor.MemberID = ""
	return s
}

func (e *scenarioEnv) rawRow(t *testing.T, id string) (kind, subject, note, details string, updatedAt time.Time) {
	t.Helper()
	if err := e.db.Raw(`SELECT kind, COALESCE(subject,''), note, details::text, updated_at FROM space_activities WHERE id = ?`, id).Row().Scan(&kind, &subject, &note, &details, &updatedAt); err != nil {
		t.Fatalf("load %s: %v", id, err)
	}
	return
}

func (e *scenarioEnv) load(t *testing.T, id string) domainactivity.Activity {
	t.Helper()
	var a domainactivity.Activity
	if err := e.db.Unscoped().Where("id = ?", id).First(&a).Error; err != nil {
		t.Fatalf("load %s: %v", id, err)
	}
	return a
}

func (e *scenarioEnv) createFeeding(t *testing.T, s scenarioSpace, who scenarioActor, when time.Time, volume int) *domainactivity.Activity {
	t.Helper()
	a, err := e.svc.Create(e.ctx, who.actor, dto.ActivityCreateInput{
		Space: s.id, Kind: "feeding", Subject: "Zeia", Details: map[string]any{"volume_ml": volume}, OccurredAt: when,
	})
	if err != nil {
		t.Fatalf("create feeding: %v", err)
	}
	return a
}

type scenarioSnapshot struct {
	note, details string
	updatedAt     time.Time
}

func (e *scenarioEnv) snap(t *testing.T, id string) scenarioSnapshot {
	t.Helper()
	_, _, note, details, upd := e.rawRow(t, id)
	return scenarioSnapshot{note, details, upd}
}

func (e *scenarioEnv) assertSame(t *testing.T, id string, before scenarioSnapshot) {
	t.Helper()
	after := e.snap(t, id)
	if after.note != before.note || after.details != before.details || !after.updatedAt.Equal(before.updatedAt) {
		t.Fatalf("row %s changed: before=%+v after=%+v", id, before, after)
	}
}

func isValidation(err error) bool {
	var ve *authorization.ValidationError
	var de *domainactivity.DetailsError
	return errors.As(err, &ve) || errors.As(err, &de)
}

func (e *scenarioEnv) seedLegacyFeeding(t *testing.T, s scenarioSpace, when time.Time, note string) string {
	t.Helper()
	id := utils.CreateUUID()
	// Rows written before structured details: NULL subject, empty details, prose note.
	if err := e.db.Exec(`INSERT INTO space_activities (id, space_id, created_by_member_id, kind, note, occurred_at, created_at, updated_at)
			VALUES (?, ?, ?, 'feeding', ?, ?, ?, ?)`, id, s.id, s.owner.memberID, note, when, when, when).Error; err != nil {
		t.Fatalf("seed legacy feeding: %v", err)
	}
	return id
}

func (e *scenarioEnv) scenarioA(t *testing.T) {
	s := e.newSpace(t, "scn-a")
	early := e.createFeeding(t, s, s.owner, feedAt(1, 18, 45), 90)
	late := e.createFeeding(t, s, s.owner, feedAt(1, 21, 30), 120)
	beforeEarly, beforeLate := e.snap(t, early.ID), e.snap(t, late.ID)

	_, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, MessageAt: feedAt(1, 21, 40), LeftoverML: feedIP(20)})
	var te *domainactivity.FeedingTargetError
	if !errors.As(err, &te) || te.Reason != "ambiguous" {
		t.Fatalf("error = %v, want FeedingTargetError ambiguous", err)
	}
	e.assertSame(t, early.ID, beforeEarly)
	e.assertSame(t, late.ID, beforeLate)

	res, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: late.ID, MessageAt: feedAt(1, 21, 40), LeftoverML: feedIP(20)})
	if err != nil || !res.Changed || res.Activity.ID != late.ID {
		t.Fatalf("report by id = %+v, %v", res, err)
	}
	var leftover int
	var reported time.Time
	if err := e.db.Raw(`SELECT (details->>'leftover_ml')::int, (details->>'leftover_reported_at')::timestamptz FROM space_activities WHERE id = ?`, late.ID).Row().Scan(&leftover, &reported); err != nil {
		t.Fatal(err)
	}
	if leftover != 20 || !reported.Equal(feedAt(1, 21, 40)) {
		t.Fatalf("21:30 row leftover=%d reported=%v", leftover, reported)
	}
	e.assertSame(t, early.ID, beforeEarly)

	// A named feeding time resolves to 21:30 as well; this later report corrects the leftover from 20 to 15.
	res, err = e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingTime: feedTP(feedAt(1, 21, 30)), MessageAt: feedAt(1, 21, 41), LeftoverML: feedIP(15)})
	if err != nil || res.Activity.ID != late.ID {
		t.Fatalf("report by time = %+v, %v", res, err)
	}
	if err := e.db.Raw(`SELECT (details->>'leftover_ml')::int FROM space_activities WHERE id = ?`, late.ID).Row().Scan(&leftover); err != nil || leftover != 15 {
		t.Fatalf("leftover after time report = %d, %v", leftover, err)
	}
	e.assertSame(t, early.ID, beforeEarly)
}

func (e *scenarioEnv) scenarioB(t *testing.T) {
	s := e.newSpace(t, "scn-b")
	feed := e.createFeeding(t, s, s.owner, feedAt(3, 12, 0), 90)
	if _, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: feed.ID, MessageAt: feedAt(3, 12, 40), LeftoverML: feedIP(70)}); err != nil {
		t.Fatal(err)
	}
	var outcome *string
	var reported time.Time
	if err := e.db.Raw(`SELECT details->>'outcome', (details->>'leftover_reported_at')::timestamptz FROM space_activities WHERE id = ?`, feed.ID).Row().Scan(&outcome, &reported); err != nil {
		t.Fatal(err)
	}
	if outcome != nil || !reported.Equal(feedAt(3, 12, 40)) {
		t.Fatalf("after leftover: outcome=%v reported=%v, want open at 12:40", outcome, reported)
	}
	if _, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: feed.ID, MessageAt: feedAt(3, 14, 0), Outcome: "expired", ExpiredML: feedIP(40)}); err != nil {
		t.Fatal(err)
	}
	got := e.load(t, feed.ID)
	if got.Details["outcome"] != "expired" {
		t.Fatalf("details = %v", got.Details)
	}
	if want := domainactivity.FeedingNote("Zeia", got.Details); got.Note != want || !strings.Contains(got.Note, "40") {
		t.Fatalf("note = %q, want %q", got.Note, want)
	}
	if err := e.db.Raw(`SELECT (details->>'leftover_reported_at')::timestamptz FROM space_activities WHERE id = ?`, feed.ID).Row().Scan(&reported); err != nil || !reported.Equal(feedAt(3, 14, 0)) {
		t.Fatalf("leftover_reported_at = %v, %v; want 14:00", reported, err)
	}
	consumed := e.consumedML(t, s.id, feedAt(3, 0, 0), feedAt(4, 0, 0))
	if consumed != 50 {
		t.Fatalf("consumed = %d, want 50", consumed)
	}
}

func (e *scenarioEnv) consumedML(t *testing.T, spaceID string, from, to time.Time) int {
	t.Helper()
	var consumed int
	if err := e.db.Raw(`SELECT COALESCE(SUM((details->>'volume_ml')::int - COALESCE((details->>'expired_ml')::int, 0)), 0)
		FROM space_activities WHERE space_id = ? AND kind = 'feeding' AND deleted_at IS NULL
		AND occurred_at >= ? AND occurred_at < ?`, spaceID, from, to).Row().Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	return consumed
}

func (e *scenarioEnv) scenarioC(t *testing.T) {
	s := e.newSpace(t, "scn-c")
	a, err := e.svc.Create(e.ctx, s.owner.actor, dto.ActivityCreateInput{Space: s.id, Kind: "feeding", Subject: "Zeia", Note: "Zeia minum 90 ml", OccurredAt: feedAt(3, 8, 0)})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var note, details string
	if err := e.db.Raw(`SELECT note, details::text FROM space_activities WHERE id = ?`, a.ID).Row().Scan(&note, &details); err != nil {
		t.Fatal(err)
	}
	if note != "Zeia minum 90 ml" || strings.ReplaceAll(details, " ", "") != "{}" {
		t.Fatalf("note=%q details=%s, want kept note and {}", note, details)
	}
}

func (e *scenarioEnv) scenarioD(t *testing.T) {
	s := e.newSpace(t, "scn-d")
	feed := e.createFeeding(t, s, s.owner, feedAt(3, 9, 0), 90)
	before := e.snap(t, feed.ID)
	_, err := e.svc.Update(e.ctx, s.owner.actor, s.id, feed.ID, dto.ActivityUpdateInput{Details: map[string]any{"outcome": "finished"}})
	if !isValidation(err) {
		t.Fatalf("update outcome error = %v, want validation", err)
	}
	e.assertSame(t, feed.ID, before)

	noteRow := &domainactivity.Activity{
		SpaceID: s.id, CreatedByMemberID: s.owner.memberID, Kind: "note", Subject: "Zeia",
		Details: domainactivity.Details{"volume_ml": 60, "leftover_ml": 10}, Note: "catatan",
		OccurredAt: feedAt(3, 10, 0), CreatedAt: feedAt(3, 10, 0), UpdatedAt: feedAt(3, 10, 0),
	}
	if err := e.repo.Create(e.ctx, noteRow); err != nil {
		t.Fatalf("seed note: %v", err)
	}
	beforeNote := e.snap(t, noteRow.ID)
	_, err = e.svc.Update(e.ctx, s.owner.actor, s.id, noteRow.ID, dto.ActivityUpdateInput{Kind: feedSP("feeding")})
	if !isValidation(err) {
		t.Fatalf("note->feeding error = %v, want validation", err)
	}
	e.assertSame(t, noteRow.ID, beforeNote)
	if kind, _, _, _, _ := e.rawRow(t, noteRow.ID); kind != "note" {
		t.Fatalf("kind = %s, want note", kind)
	}
}

func (e *scenarioEnv) scenarioE(t *testing.T) {
	s := e.newSpace(t, "scn-e")
	when := feedAt(3, 15, 0)
	for name, details := range map[string]map[string]any{
		"leftover": {"volume_ml": 60, "leftover_ml": 35},
		"finished": {"volume_ml": 60, "outcome": "finished"},
		"expired":  {"volume_ml": 60, "outcome": "expired", "expired_ml": 30},
	} {
		a, err := e.svc.Create(e.ctx, s.owner.actor, dto.ActivityCreateInput{Space: s.id, Kind: "feeding", Subject: "Zeia", Details: details, OccurredAt: when})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var reported time.Time
		if err := e.db.Raw(`SELECT (details->>'leftover_reported_at')::timestamptz FROM space_activities WHERE id = ?`, a.ID).Row().Scan(&reported); err != nil || !reported.Equal(when) {
			t.Fatalf("%s: leftover_reported_at = %v, %v; want %v", name, reported, err, when)
		}
	}
	var rows int
	if err := e.db.Raw(`SELECT COUNT(*) FROM space_activities WHERE space_id = ?`, s.id).Row().Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("rows = %d, %v; want 3", rows, err)
	}
	_, err := e.svc.Create(e.ctx, s.owner.actor, dto.ActivityCreateInput{Space: s.id, Kind: "feeding", Subject: "Zeia", Details: map[string]any{"volume_ml": 60, "leftover_ml": 70}, OccurredAt: when})
	if !isValidation(err) {
		t.Fatalf("leftover > volume error = %v, want validation", err)
	}
	if err := e.db.Raw(`SELECT COUNT(*) FROM space_activities WHERE space_id = ?`, s.id).Row().Scan(&rows); err != nil || rows != 3 {
		t.Fatalf("rows after refusal = %d, %v; want 3", rows, err)
	}
}

func (e *scenarioEnv) scenarioF(t *testing.T) {
	s := e.newSpace(t, "scn-f")
	other := e.newSpace(t, "scn-f-other")
	ownerFeed := e.createFeeding(t, s, s.owner, feedAt(4, 9, 0), 90)
	beforeOwner := e.snap(t, ownerFeed.ID)
	foreign := e.createFeeding(t, other, other.owner, feedAt(4, 9, 5), 90)
	beforeForeign := e.snap(t, foreign.ID)

	report := func(who scenarioActor, id string) error {
		_, err := e.svc.ReportFeedingLeftover(e.ctx, who.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: id, MessageAt: feedAt(4, 9, 30), LeftoverML: feedIP(10)})
		return err
	}
	if err := report(s.viewer, ownerFeed.ID); !errors.Is(err, authorization.ErrForbidden) {
		t.Fatalf("viewer error = %v, want forbidden", err)
	}
	if err := report(s.member, ownerFeed.ID); !errors.Is(err, authorization.ErrForbidden) {
		t.Fatalf("member on owner's feeding error = %v, want forbidden", err)
	}
	e.assertSame(t, ownerFeed.ID, beforeOwner)
	if err := report(s.outside, ownerFeed.ID); !errors.Is(err, authorization.ErrNotFound) {
		t.Fatalf("non-member error = %v, want not found", err)
	}
	e.assertSame(t, ownerFeed.ID, beforeOwner)
	if err := report(s.owner, foreign.ID); !errors.Is(err, authorization.ErrNotFound) {
		t.Fatalf("other Space's feeding error = %v, want not found", err)
	}
	e.assertSame(t, foreign.ID, beforeForeign)

	// A member may report on their own feeding.
	own := e.createFeeding(t, s, s.member, feedAt(4, 10, 0), 80)
	if err := report(s.member, own.ID); err != nil {
		t.Fatalf("member on own feeding: %v", err)
	}

	// An owner may report on and update a feeding a member created.
	memberFeed := e.createFeeding(t, s, s.member, feedAt(4, 9, 15), 100)
	if err := report(s.owner, memberFeed.ID); err != nil {
		t.Fatalf("owner on member's feeding: %v", err)
	}
	if _, err := e.svc.Update(e.ctx, s.owner.actor, s.id, memberFeed.ID, dto.ActivityUpdateInput{Details: map[string]any{"volume_ml": 110}}); err != nil {
		t.Fatalf("owner update on member's feeding: %v", err)
	}
	got := e.load(t, memberFeed.ID)
	if got.Details["leftover_ml"] != float64(10) || got.Details["volume_ml"] != float64(110) || got.CreatedByMemberID != s.member.memberID {
		t.Fatalf("member's feeding after owner changes = %+v", got)
	}
}

func (e *scenarioEnv) assertLegacyReportKeepsProse(t *testing.T, s scenarioSpace, prose string) {
	t.Helper()
	reported := e.seedLegacyFeeding(t, s, feedAt(5, 8, 0), prose)
	res, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: reported, MessageAt: feedAt(5, 9, 0), LeftoverML: feedIP(20)})
	if err != nil || !res.Changed {
		t.Fatalf("report legacy = %+v, %v", res, err)
	}
	_, subject, note, details, updatedAt := e.rawRow(t, reported)
	if note != prose || res.Activity.Note != prose {
		t.Fatalf("note = %q / %q, want prose kept", note, res.Activity.Note)
	}
	if !strings.Contains(details, `"leftover_ml": 20`) || subject != "" || !updatedAt.After(feedAt(5, 8, 0)) {
		t.Fatalf("row after report: subject=%q details=%s updated_at=%v", subject, details, updatedAt)
	}
}

func (e *scenarioEnv) scenarioH(t *testing.T) {
	s := e.newSpace(t, "scn-h")
	const prose = "Feeding Baby Zeia — volume 60 ml"

	e.assertLegacyReportKeepsProse(t, s, prose)

	updated := e.seedLegacyFeeding(t, s, feedAt(5, 10, 0), prose)
	got, err := e.svc.Update(e.ctx, s.owner.actor, s.id, updated, dto.ActivityUpdateInput{Details: map[string]any{"volume_ml": 60}})
	if err != nil || got.Note != prose {
		t.Fatalf("volume update = %+v, %v; want prose kept", got, err)
	}
	if _, _, note, details, _ := e.rawRow(t, updated); note != prose || !strings.Contains(details, `"volume_ml": 60`) {
		t.Fatalf("after volume update: note=%q details=%s", note, details)
	}
	later := feedAt(5, 10, 15)
	if got, err = e.svc.Update(e.ctx, s.owner.actor, s.id, updated, dto.ActivityUpdateInput{OccurredAt: &later}); err != nil || got.Note != prose {
		t.Fatalf("occurred_at update = %+v, %v; want prose kept", got, err)
	}
	if _, _, note, _, _ := e.rawRow(t, updated); note != prose {
		t.Fatalf("after occurred_at update: note=%q", note)
	}
	// A later report on that row still keeps the prose note.
	if _, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: updated, MessageAt: feedAt(5, 11, 0), Outcome: "finished"}); err != nil {
		t.Fatal(err)
	}
	if _, _, note, _, _ := e.rawRow(t, updated); note != prose {
		t.Fatalf("after report: note=%q", note)
	}
}

func (e *scenarioEnv) scenarioI(t *testing.T) {
	s := e.newSpace(t, "scn-i")
	feed := e.createFeeding(t, s, s.owner, feedAt(5, 12, 0), 90)
	if _, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: feed.ID, MessageAt: feedAt(5, 13, 0), LeftoverML: feedIP(30)}); err != nil {
		t.Fatal(err)
	}
	got := e.load(t, feed.ID)
	if want := domainactivity.FeedingNote("Zeia", got.Details); got.Note != want || !strings.Contains(got.Note, "sisa 30 ml") {
		t.Fatalf("note after report = %q, want %q", got.Note, want)
	}
	if _, err := e.svc.Update(e.ctx, s.owner.actor, s.id, feed.ID, dto.ActivityUpdateInput{Details: map[string]any{"volume_ml": 120}}); err != nil {
		t.Fatal(err)
	}
	got = e.load(t, feed.ID)
	if want := domainactivity.FeedingNote("Zeia", got.Details); got.Note != want || !strings.Contains(got.Note, "volume 120 ml") {
		t.Fatalf("note after update = %q, want %q", got.Note, want)
	}
	if _, err := e.svc.Update(e.ctx, s.owner.actor, s.id, feed.ID, dto.ActivityUpdateInput{Details: map[string]any{"volume_ml": nil}}); err != nil {
		t.Fatal(err)
	}
	got = e.load(t, feed.ID)
	if want := domainactivity.FeedingNote("Zeia", got.Details); got.Note != want || strings.Contains(got.Note, "volume") {
		t.Fatalf("note after volume removal = %q, want %q", got.Note, want)
	}
}

func (e *scenarioEnv) scenarioJ(t *testing.T) {
	s := e.newSpace(t, "scn-j")
	feed := e.createFeeding(t, s, s.owner, feedAt(5, 14, 0), 90)
	if _, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: feed.ID, MessageAt: feedAt(5, 15, 0), Outcome: "finished"}); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: feed.ID, MessageAt: feedAt(5, 15, 10), LeftoverML: feedIP(30)})
	if err != nil || !res.Changed {
		t.Fatalf("reopen = %+v, %v", res, err)
	}
	got := e.load(t, feed.ID)
	if _, ok := got.Details["outcome"]; ok {
		t.Fatalf("outcome kept: %v", got.Details)
	}
	if _, ok := got.Details["expired_ml"]; ok {
		t.Fatalf("expired_ml kept: %v", got.Details)
	}
	if want := "Feeding Zeia — volume 90 ml; sisa 30 ml"; got.Note != want {
		t.Fatalf("note = %q, want %q", got.Note, want)
	}
}

func (e *scenarioEnv) scenarioK(t *testing.T) {
	s := e.newSpace(t, "scn-k")
	a, err := e.svc.Create(e.ctx, s.owner.actor, dto.ActivityCreateInput{Space: s.id, Kind: "feeding", Details: map[string]any{"volume_ml": 60}, OccurredAt: feedAt(5, 16, 0)})
	if err != nil {
		t.Fatal(err)
	}
	var isNull bool
	if err := e.db.Raw(`SELECT subject IS NULL FROM space_activities WHERE id = ?`, a.ID).Row().Scan(&isNull); err != nil || !isNull {
		t.Fatalf("subject IS NULL = %v, %v", isNull, err)
	}
}

func (e *scenarioEnv) scenarioL(t *testing.T) {
	s := e.newSpace(t, "scn-l")
	row := &domainactivity.Activity{
		SpaceID: s.id, CreatedByMemberID: s.owner.memberID, Kind: "note", Subject: "Zeia",
		Details: domainactivity.Details{"volume_ml": 60}, Note: "catatan susu",
		OccurredAt: feedAt(5, 9, 0), CreatedAt: feedAt(5, 9, 0), UpdatedAt: feedAt(5, 9, 0),
	}
	if err := e.repo.Create(e.ctx, row); err != nil {
		t.Fatal(err)
	}
	for round := range 40 {
		if err := e.db.Exec(`UPDATE space_activities SET kind = 'note', details = '{"volume_ml":60}' WHERE id = ?`, row.ID).Error; err != nil {
			t.Fatal(err)
		}
		errs := e.racingUpdateErrs(s, row.ID)
		assertOnlyValidationErrs(t, round, errs)
		if e.isForgedFeeding(t, row.ID) {
			t.Fatalf("round %d: a feeding holds leftover_ml that never went through the report (errors %v)", round, errs)
		}
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("round %d: errors = %v, want exactly one update refused", round, errs)
		}
	}
}

func (e *scenarioEnv) racingUpdateErrs(s scenarioSpace, rowID string) []error {
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = e.svc.Update(e.ctx, s.owner.actor, s.id, rowID, dto.ActivityUpdateInput{Kind: feedSP("feeding")})
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = e.svc.Update(e.ctx, s.owner.actor, s.id, rowID, dto.ActivityUpdateInput{Details: map[string]any{"leftover_ml": 10}})
	}()
	wg.Wait()
	return errs
}

func assertOnlyValidationErrs(t *testing.T, round int, errs []error) {
	t.Helper()
	for _, err := range errs {
		if err != nil && !isValidation(err) {
			t.Fatalf("round %d: unexpected error %v", round, err)
		}
	}
}

func (e *scenarioEnv) isForgedFeeding(t *testing.T, id string) bool {
	t.Helper()
	var forged bool
	if err := e.db.Raw(`SELECT kind = 'feeding' AND jsonb_exists(details, 'leftover_ml') FROM space_activities WHERE id = ?`, id).Row().Scan(&forged); err != nil {
		t.Fatal(err)
	}
	return forged
}

func (e *scenarioEnv) scenarioM(t *testing.T) {
	s := e.newSpace(t, "scn-m")
	feed := e.createFeeding(t, s, s.owner, feedAt(5, 17, 0), 90)
	before := e.snap(t, feed.ID)
	if _, err := e.svc.ReportFeedingLeftover(e.ctx, s.owner.actor, dto.FeedingLeftoverInput{Space: s.id, FeedingID: feed.ID, MessageAt: feedAt(5, 17, 30), LeftoverML: feedIP(9_000_000_000_000_000_000)}); !isValidation(err) {
		t.Fatalf("9e18 leftover error = %v, want validation", err)
	}
	if _, err := e.svc.Update(e.ctx, s.owner.actor, s.id, feed.ID, dto.ActivityUpdateInput{Details: map[string]any{"volume_ml": domainactivity.MaxFeedingML + 1}}); !isValidation(err) {
		t.Fatalf("volume over cap error = %v, want validation", err)
	}
	e.assertSame(t, feed.ID, before)
	if _, err := e.svc.Create(e.ctx, s.owner.actor, dto.ActivityCreateInput{Space: s.id, Kind: "mood", Note: "x", Details: map[string]any{"a": 1e300}, OccurredAt: feedAt(5, 17, 0)}); !isValidation(err) {
		t.Fatalf("1e300 error = %v, want validation", err)
	}
}

func (e *scenarioEnv) scenarioG(t *testing.T) {
	s := e.newSpace(t, "scn-g")
	a, err := e.svc.Create(e.ctx, s.owner.actor, dto.ActivityCreateInput{Space: s.id, Kind: "Bathing", Subject: "Zeia", Note: "mandi", OccurredAt: feedAt(4, 17, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if kind, _, _, _, _ := e.rawRow(t, a.ID); kind != "bath" {
		t.Fatalf("stored kind = %q, want bath", kind)
	}
	list, err := e.svc.List(e.ctx, s.owner.actor, dto.ActivityListInput{Space: s.id, Kind: "bathing"})
	if err != nil || len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("list bathing = %+v, %v", list, err)
	}
}

// actorFor builds an ActorContext with the permissions the seeded role holds.
func actorFor(t *testing.T, db *gorm.DB, spaceID, userID, memberID, role string) domainidentity.ActorContext {
	t.Helper()
	var perms []string
	if err := db.Raw(`SELECT p.resource || ':' || p.action FROM roles r
		JOIN role_permissions rp ON rp.role_id = r.id
		JOIN permissions p ON p.id = rp.permission_id AND p.deleted_at IS NULL
		WHERE r.name = ? AND r.deleted_at IS NULL`, role).Scan(&perms).Error; err != nil || len(perms) == 0 {
		t.Fatalf("permissions for %s: %v, %v", role, perms, err)
	}
	set := make(map[string]struct{}, len(perms))
	for _, p := range perms {
		set[p] = struct{}{}
	}
	return domainidentity.ActorContext{UserID: userID, SpaceID: spaceID, MemberID: memberID, RoleName: role, Permissions: set, Source: "mcp"}
}
