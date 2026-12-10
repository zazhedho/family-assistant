package integration

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	domainreminder "family-assistant/internal/domain/reminder"
	reminderRepo "family-assistant/internal/repositories/reminder"
	"family-assistant/utils"

	"gorm.io/gorm"
)

type replaceFixture struct {
	spaceID  string
	memberID string
}

func TestReminderReplaceKeyAgainstPostgres(t *testing.T) {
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

	e := &replaceEnv{
		db:   db,
		repo: reminderRepo.NewRepository(db),
		ctx:  context.Background(),
		base: time.Now().UTC().Truncate(time.Second).Add(24 * time.Hour),
		now:  time.Now().UTC().Truncate(time.Millisecond),
	}

	t.Run("replaced", e.testReplaced)
	t.Run("kept_existing", e.testKeptExisting)
	t.Run("completes_sent", e.testCompletesSent)
	t.Run("isolation", e.testIsolation)
	t.Run("concurrent", e.testConcurrent)
}

type replaceEnv struct {
	db   *gorm.DB
	repo interface {
		CreateReplacing(context.Context, *domainreminder.Reminder, time.Time) (domainreminder.ReplaceResult, error)
	}
	ctx  context.Context
	base time.Time
	now  time.Time
}

func (e *replaceEnv) newReminder(f replaceFixture, key *string, at time.Time) *domainreminder.Reminder {
	return &domainreminder.Reminder{
		SpaceID:           f.spaceID,
		CreatedByMemberID: f.memberID,
		Title:             "care",
		ScheduledAt:       at,
		Status:            domainreminder.StatusPending,
		ReplaceKey:        key,
	}
}

func (e *replaceEnv) pendingIDs(t *testing.T, f replaceFixture, key string) []string {
	t.Helper()
	var ids []string
	if err := e.db.Raw(`SELECT id FROM reminders WHERE space_id = ? AND replace_key = ? AND status = 'PENDING' AND deleted_at IS NULL`, f.spaceID, key).Scan(&ids).Error; err != nil {
		t.Fatal(err)
	}
	return ids
}

func (e *replaceEnv) reminderRowState(t *testing.T, id string) (string, bool, bool) {
	t.Helper()
	var status string
	var completed, deleted bool
	if err := e.db.Raw(`SELECT status, completed_at IS NOT NULL, deleted_at IS NOT NULL FROM reminders WHERE id = ?`, id).Row().Scan(&status, &completed, &deleted); err != nil {
		t.Fatal(err)
	}
	return status, completed, deleted
}

func (e *replaceEnv) nullKeyPending(t *testing.T, spaceID string) int64 {
	t.Helper()
	var nullPending int64
	if err := e.db.Raw(`SELECT COUNT(*) FROM reminders WHERE space_id = ? AND replace_key IS NULL AND status = 'PENDING' AND deleted_at IS NULL`, spaceID).Scan(&nullPending).Error; err != nil {
		t.Fatal(err)
	}
	return nullPending
}

func wantReplaceOutcome(t *testing.T, label string, got domainreminder.ReplaceResult, err error, want domainreminder.ReplaceOutcome, wantText string) {
	t.Helper()
	if err != nil || got.Outcome != want {
		t.Fatalf("%s = %+v, %v; want %s", label, got, err, wantText)
	}
}

func (e *replaceEnv) testReplaced(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "replaced")
	key := "care-replaced"
	first, err := e.repo.CreateReplacing(e.ctx, e.newReminder(f, &key, e.base), e.now)
	wantReplaceOutcome(t, "first", first, err, domainreminder.ReplaceOutcomeCreated, "created")
	second, err := e.repo.CreateReplacing(e.ctx, e.newReminder(f, &key, e.base.Add(time.Hour)), e.now)
	wantReplaceOutcome(t, "second", second, err, domainreminder.ReplaceOutcomeReplaced, "replaced")
	if len(second.Replaced) != 1 || second.Replaced[0].ID != first.Reminder.ID {
		t.Fatalf("replaced = %+v, want only the first reminder", second.Replaced)
	}
	ids := e.pendingIDs(t, f, key)
	if len(ids) != 1 || ids[0] != second.Reminder.ID {
		t.Fatalf("pending ids = %v, want only %s", ids, second.Reminder.ID)
	}
	var status string
	var deleted bool
	if err := e.db.Raw(`SELECT status, deleted_at IS NOT NULL FROM reminders WHERE id = ?`, first.Reminder.ID).Row().Scan(&status, &deleted); err != nil {
		t.Fatal(err)
	}
	if status != "CANCELLED" || !deleted {
		t.Fatalf("old row status=%s deleted=%v, want CANCELLED and soft-deleted", status, deleted)
	}
}

func (e *replaceEnv) testKeptExisting(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "kept")
	key := "care-kept"
	later, err := e.repo.CreateReplacing(e.ctx, e.newReminder(f, &key, e.base.Add(2*time.Hour)), e.now)
	wantReplaceOutcome(t, "later", later, err, domainreminder.ReplaceOutcomeCreated, "created")
	earlier, err := e.repo.CreateReplacing(e.ctx, e.newReminder(f, &key, e.base), e.now)
	wantReplaceOutcome(t, "earlier", earlier, err, domainreminder.ReplaceOutcomeKeptExisting, "kept_existing")
	if earlier.Reminder == nil || earlier.Reminder.ID != later.Reminder.ID {
		t.Fatalf("kept reminder = %+v, want %s", earlier.Reminder, later.Reminder.ID)
	}
	var total int64
	if err := e.db.Raw(`SELECT COUNT(*) FROM reminders WHERE space_id = ? AND replace_key = ?`, f.spaceID, key).Scan(&total).Error; err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("rows = %d, want 1 (nothing inserted)", total)
	}
	if ids := e.pendingIDs(t, f, key); len(ids) != 1 || ids[0] != later.Reminder.ID {
		t.Fatalf("pending ids = %v, want only %s", ids, later.Reminder.ID)
	}
}

func (e *replaceEnv) testCompletesSent(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "sent")
	key := "care-sent"
	other := "care-sent-other"
	sent, err := e.repo.CreateReplacing(e.ctx, e.newReminder(f, &key, e.base), e.now)
	if err != nil {
		t.Fatal(err)
	}
	otherSent, err := e.repo.CreateReplacing(e.ctx, e.newReminder(f, &other, e.base), e.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.db.Exec(`UPDATE reminders SET status = 'SENT', notified_at = ? WHERE id IN ?`, e.now, []string{sent.Reminder.ID, otherSent.Reminder.ID}).Error; err != nil {
		t.Fatal(err)
	}
	next, err := e.repo.CreateReplacing(e.ctx, e.newReminder(f, &key, e.base.Add(4*time.Hour)), e.now)
	wantReplaceOutcome(t, "next", next, err, domainreminder.ReplaceOutcomeCreated, "created")
	if len(next.Completed) != 1 || next.Completed[0].ID != sent.Reminder.ID {
		t.Fatalf("completed = %+v, want only %s", next.Completed, sent.Reminder.ID)
	}
	if status, completed, deleted := e.reminderRowState(t, sent.Reminder.ID); status != "COMPLETED" || !completed || deleted {
		t.Fatalf("sent row status=%s completed=%v deleted=%v, want COMPLETED, not deleted", status, completed, deleted)
	}
	if status, completed, _ := e.reminderRowState(t, otherSent.Reminder.ID); status != "SENT" || completed {
		t.Fatalf("other-key row status=%s completed=%v, want untouched SENT", status, completed)
	}
}

func (e *replaceEnv) testIsolation(t *testing.T) {
	a := seedReplaceFixture(t, e.db, "iso-a")
	b := seedReplaceFixture(t, e.db, "iso-b")
	key := "care-iso"
	inA, err := e.repo.CreateReplacing(e.ctx, e.newReminder(a, &key, e.base), e.now)
	if err != nil {
		t.Fatal(err)
	}
	inB, err := e.repo.CreateReplacing(e.ctx, e.newReminder(b, &key, e.base), e.now)
	wantReplaceOutcome(t, "other space", inB, err, domainreminder.ReplaceOutcomeCreated, "created")
	nullOne, err := e.repo.CreateReplacing(e.ctx, e.newReminder(a, nil, e.base), e.now)
	wantReplaceOutcome(t, "null key one", nullOne, err, domainreminder.ReplaceOutcomeNone, "none")
	nullTwo, err := e.repo.CreateReplacing(e.ctx, e.newReminder(a, nil, e.base), e.now)
	wantReplaceOutcome(t, "null key two", nullTwo, err, domainreminder.ReplaceOutcomeNone, "none")
	replacement, err := e.repo.CreateReplacing(e.ctx, e.newReminder(a, &key, e.base.Add(time.Hour)), e.now)
	wantReplaceOutcome(t, "replacement", replacement, err, domainreminder.ReplaceOutcomeReplaced, "replaced")
	if len(replacement.Replaced) != 1 || replacement.Replaced[0].ID != inA.Reminder.ID {
		t.Fatalf("replaced = %+v, want only space A's first reminder", replacement.Replaced)
	}
	if ids := e.pendingIDs(t, b, key); len(ids) != 1 || ids[0] != inB.Reminder.ID {
		t.Fatalf("space B pending = %v, want untouched %s", ids, inB.Reminder.ID)
	}
	if nullPending := e.nullKeyPending(t, a.spaceID); nullPending != 2 {
		t.Fatalf("null-key pending rows = %d, want 2 untouched", nullPending)
	}
}

func (e *replaceEnv) testConcurrent(t *testing.T) {
	f := seedReplaceFixture(t, e.db, "concurrent")
	const workers = 4
	key := "care-concurrent"
	latest := e.base.Add(workers * time.Hour)
	errs := e.runConcurrentReplaces(f, key, workers)

	for i, err := range errs {
		if err != nil && !errors.Is(err, domainreminder.ErrReplaceKeyConflict) {
			t.Fatalf("worker %d: unexpected error %v", i, err)
		}
	}
	var rows []domainreminder.Reminder
	if err := e.db.Where("space_id = ? AND replace_key = ? AND status = ?", f.spaceID, key, domainreminder.StatusPending).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("pending non-deleted rows = %d, want exactly 1 (errs=%v)", len(rows), errs)
	}
	// A worker that exhausts its single retry returns ErrReplaceKeyConflict
	// and writes nothing, so the latest time only survives when its worker
	// succeeded. In every case the survivor must not be earlier than any
	// successful worker's time.
	maxSucceeded := e.maxSucceededAt(errs)
	if rows[0].ScheduledAt.Before(maxSucceeded) {
		t.Fatalf("surviving row scheduled_at = %s, earlier than successful worker at %s (errs=%v)", rows[0].ScheduledAt, maxSucceeded, errs)
	}
	if errs[workers-1] == nil && !rows[0].ScheduledAt.Equal(latest) {
		t.Fatalf("latest worker succeeded but survivor = %s, want %s", rows[0].ScheduledAt, latest)
	}
}

// runConcurrentReplaces starts all workers together and returns their errors.
func (e *replaceEnv) runConcurrentReplaces(f replaceFixture, key string, workers int) []error {
	start := make(chan struct{})
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			k := key
			r := e.newReminder(f, &k, e.base.Add(time.Duration(i+1)*time.Hour))
			<-start
			_, errs[i] = e.repo.CreateReplacing(e.ctx, r, e.now)
		}(i)
	}
	close(start)
	wg.Wait()
	return errs
}

func (e *replaceEnv) maxSucceededAt(errs []error) time.Time {
	var maxSucceeded time.Time
	for i, err := range errs {
		at := e.base.Add(time.Duration(i+1) * time.Hour)
		if err == nil && at.After(maxSucceeded) {
			maxSucceeded = at
		}
	}
	return maxSucceeded
}

// seedReplaceFixture creates the minimum prerequisite rows for reminders: a
// user, a personal space, and the owner's space member.
func seedReplaceFixture(t *testing.T, db *gorm.DB, label string) replaceFixture {
	t.Helper()
	userID, spaceID, memberID := utils.CreateUUID(), utils.CreateUUID(), utils.CreateUUID()
	var roleID string
	if err := db.Raw(`SELECT id FROM roles ORDER BY created_at LIMIT 1`).Scan(&roleID).Error; err != nil || roleID == "" {
		t.Fatalf("seed role lookup: %q, %v", roleID, err)
	}
	steps := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, name, email, password) VALUES (?, ?, ?, '')`, []any{userID, "Replace " + label, label + "@replace.example.test"}},
		{`INSERT INTO spaces (id, name, type, category, created_by_user_id) VALUES (?, ?, 'PERSONAL', 'personal', ?)`, []any{spaceID, "Space " + label, userID}},
		{`INSERT INTO space_members (id, space_id, user_id, role_id) VALUES (?, ?, ?, ?)`, []any{memberID, spaceID, userID, roleID}},
	}
	for _, step := range steps {
		if err := db.Exec(step.sql, step.args...).Error; err != nil {
			t.Fatalf("seed fixture %s: %v", label, err)
		}
	}
	return replaceFixture{spaceID: spaceID, memberID: memberID}
}
