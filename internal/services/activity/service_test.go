package serviceactivity

import (
	"context"
	"errors"
	"testing"
	"time"

	domainactivity "family-assistant/internal/domain/activity"
	domainaudit "family-assistant/internal/domain/audit"
	domainidentity "family-assistant/internal/domain/identity"
	domainspace "family-assistant/internal/domain/space"
	"family-assistant/internal/dto"
	interfaceactivity "family-assistant/internal/interfaces/activity"
	"family-assistant/internal/services/authorization"
	"gorm.io/gorm"
)

const testSpaceEditorRole = "space_editor"

type activityRepositoryStub struct {
	created  *domainactivity.Activity
	listed   []domainactivity.Activity
	listErr  error
	filter   domainactivity.ListFilter
	found    *domainactivity.Activity
	updated  bool
	deleted  bool
	update   domainactivity.UpdateFields
	updateID string
	deleteID string

	lockedCalls int
	findCalls   int

	reportCalls  int
	reportReq    domainactivity.FeedingReportRequest
	reportTarget *domainactivity.Activity
	reportResult *domainactivity.FeedingReportResult
	reportErr    error
}

func (s *activityRepositoryStub) Create(_ context.Context, activity *domainactivity.Activity) error {
	snapshot := *activity
	s.created = &snapshot
	return nil
}

func (s *activityRepositoryStub) List(_ context.Context, filter domainactivity.ListFilter) ([]domainactivity.Activity, error) {
	s.filter = filter
	return append([]domainactivity.Activity(nil), s.listed...), s.listErr
}

func (s *activityRepositoryStub) FindByIDInSpace(_ context.Context, _, _ string) (*domainactivity.Activity, error) {
	s.findCalls++
	if s.found == nil {
		return nil, gorm.ErrRecordNotFound
	}
	snapshot := *s.found
	return &snapshot, nil
}

func (s *activityRepositoryStub) Update(_ context.Context, _, activityID string, fields domainactivity.UpdateFields, _ time.Time) error {
	s.updated, s.updateID, s.update = true, activityID, fields
	return nil
}

// UpdateLocked hands prepare a copy of found (the "locked" row) and returns
// it with the fields applied, as the database would.
func (s *activityRepositoryStub) UpdateLocked(_ context.Context, _, activityID string, prepare func(*domainactivity.Activity) (domainactivity.UpdateFields, error), now time.Time) (*domainactivity.Activity, error) {
	s.lockedCalls++
	if s.found == nil {
		return nil, gorm.ErrRecordNotFound
	}
	current := *s.found
	current.Details = domainactivity.ApplyDetailsPatch(s.found.Details, nil)
	fields, err := prepare(&current)
	if err != nil {
		return nil, err
	}
	s.updated, s.updateID, s.update = true, activityID, fields
	if fields.Kind != nil {
		current.Kind = *fields.Kind
	}
	if fields.Subject != nil {
		current.Subject = *fields.Subject
	}
	if fields.Note != nil {
		current.Note = *fields.Note
	}
	if fields.OccurredAt != nil {
		current.OccurredAt = *fields.OccurredAt
	}
	current.Details = domainactivity.ApplyDetailsPatch(current.Details, fields.DetailsPatch)
	current.UpdatedAt = now
	return &current, nil
}

func (s *activityRepositoryStub) SoftDelete(_ context.Context, _, activityID string, _ time.Time) error {
	s.deleted, s.deleteID = true, activityID
	return nil
}

func (s *activityRepositoryStub) ReportFeeding(_ context.Context, req domainactivity.FeedingReportRequest) (*domainactivity.FeedingReportResult, error) {
	s.reportCalls++
	s.reportReq = req
	if s.reportErr != nil {
		return nil, s.reportErr
	}
	if s.reportTarget != nil && req.CanMutate != nil && !req.CanMutate(s.reportTarget) {
		return nil, domainactivity.ErrFeedingForbidden
	}
	if s.reportResult == nil {
		return nil, errors.New("activity repository stub: ReportFeeding not configured")
	}
	return s.reportResult, nil
}

type activitySpaceRepositoryStub struct {
	members []domainspace.ResolvedMembership
}

func (s *activitySpaceRepositoryStub) CreateWithOwner(context.Context, *domainspace.Space, *domainspace.Member) error {
	return nil
}
func (s *activitySpaceRepositoryStub) ListActiveByUserID(context.Context, string) ([]domainspace.ResolvedMembership, error) {
	return nil, nil
}
func (s *activitySpaceRepositoryStub) FindActiveMembership(context.Context, string, string) (*domainspace.ResolvedMembership, error) {
	return nil, nil
}
func (s *activitySpaceRepositoryStub) ListActiveMembers(_ context.Context, spaceID string) ([]domainspace.ResolvedMembership, error) {
	result := make([]domainspace.ResolvedMembership, 0, len(s.members))
	for _, member := range s.members {
		if member.SpaceID == spaceID && member.Status == domainspace.StatusActive {
			result = append(result, member)
		}
	}
	return result, nil
}

func (s *activitySpaceRepositoryStub) Update(context.Context, string, domainspace.SpaceUpdateFields, time.Time) error {
	return nil
}
func (s *activitySpaceRepositoryStub) Archive(context.Context, string, time.Time) error {
	return nil
}
func (s *activitySpaceRepositoryStub) UpdateMemberRole(context.Context, string, string, string, time.Time) error {
	return nil
}
func (s *activitySpaceRepositoryStub) RemoveMember(context.Context, string, string, time.Time) error {
	return nil
}
func (s *activitySpaceRepositoryStub) CountActiveOwners(context.Context, string) (int64, error) {
	return 1, nil
}

type activityAuditStub struct {
	events []domainaudit.AuditEvent
}

func (s *activityAuditStub) Store(_ context.Context, event domainaudit.AuditEvent) error {
	s.events = append(s.events, event)
	return nil
}

func activityActor(spaceID, memberID string, permissions ...string) domainidentity.ActorContext {
	permissionSet := make(map[string]struct{}, len(permissions))
	for _, permission := range permissions {
		permissionSet[permission] = struct{}{}
	}
	return domainidentity.ActorContext{
		UserID: "user-1", SpaceID: spaceID, MemberID: memberID, SpaceType: domainspace.TypeShared,
		Permissions: permissionSet, Source: "mcp", Channel: "whatsapp", ExternalID: "profile-1",
	}
}

func activityService(repo *activityRepositoryStub, spaces *activitySpaceRepositoryStub, audit *activityAuditStub) interfaceactivity.ServiceActivityInterface {
	return NewService(repo, spaces, authorization.NewAuthorizer(), audit)
}

func TestCreateActivityTrimsAndPersistsActorScope(t *testing.T) {
	repo := &activityRepositoryStub{}
	spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{{ID: "member-1", SpaceID: "space-1", UserID: "user-1", Status: domainspace.StatusActive}}}
	service := activityService(repo, spaces, &activityAuditStub{})
	occurredAt := time.Date(2026, 9, 22, 8, 30, 0, 0, time.UTC)

	created, err := service.Create(context.Background(), activityActor("space-1", "member-1", "activities:create"), dto.ActivityCreateInput{
		Space: " space-1 ", Kind: " breastfeeding ", Note: " 10 minutes left side ", OccurredAt: occurredAt,
	})
	if err != nil {
		t.Fatalf("create activity: %v", err)
	}
	if created == nil || repo.created == nil || repo.created.SpaceID != "space-1" || repo.created.CreatedByMemberID != "member-1" || repo.created.Kind != "breastfeeding" || repo.created.Note != "10 minutes left side" || !repo.created.OccurredAt.Equal(occurredAt) {
		t.Fatalf("created activity = %+v", repo.created)
	}
}

func TestListActivityScopesFilterAndRequiresMembership(t *testing.T) {
	from := time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	repo := &activityRepositoryStub{listed: []domainactivity.Activity{{ID: "activity-1", SpaceID: "space-1", Kind: "diaper"}}}
	spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{{ID: "member-1", SpaceID: "space-1", UserID: "user-1", Status: domainspace.StatusActive}}}
	service := activityService(repo, spaces, &activityAuditStub{})

	got, err := service.List(context.Background(), activityActor("space-1", "member-1", "activities:list"), dto.ActivityListInput{Space: "space-1", Kind: " diaper ", Search: " wet diaper ", From: &from, To: &to, Limit: 20})
	if err != nil {
		t.Fatalf("list activity: %v", err)
	}
	if len(got) != 1 || repo.filter.SpaceID != "space-1" || repo.filter.Kind != "diaper" || repo.filter.From == nil || repo.filter.To == nil || repo.filter.Limit != 20 {
		t.Fatalf("list filter/result = %+v/%+v", repo.filter, got)
	}
	if repo.filter.Search != "wet diaper" {
		t.Fatalf("search = %q, want trimmed search", repo.filter.Search)
	}
}

func TestListSearchRequiresPermissionAndActiveSpaceMembership(t *testing.T) {
	for _, scenario := range []struct {
		name, permission, memberSpace, memberStatus string
		wantErr                                     error
	}{
		{name: "missing permission", memberSpace: "space-1", memberStatus: domainspace.StatusActive, wantErr: authorization.ErrForbidden},
		{name: "other space", permission: "activities:list", memberSpace: "space-2", memberStatus: domainspace.StatusActive, wantErr: authorization.ErrNotFound},
		{name: "inactive member", permission: "activities:list", memberSpace: "space-1", memberStatus: "removed", wantErr: authorization.ErrNotFound},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			repo := &activityRepositoryStub{}
			spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{
				{ID: "member-1", SpaceID: scenario.memberSpace, UserID: "user-1", Status: scenario.memberStatus},
			}}
			service := activityService(repo, spaces, &activityAuditStub{})
			_, err := service.List(context.Background(), activityActor("space-1", "member-1", scenario.permission), dto.ActivityListInput{Search: "milk"})
			if !errors.Is(err, scenario.wantErr) {
				t.Fatalf("error = %v, want %v", err, scenario.wantErr)
			}
			if repo.filter.SpaceID != "" {
				t.Fatal("unauthorized search reached activity repository")
			}
		})
	}
}

func TestCreateActivityRequiresOccurredAt(t *testing.T) {
	repo := &activityRepositoryStub{}
	spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{{ID: "member-1", SpaceID: "space-1", UserID: "user-1", Status: domainspace.StatusActive}}}
	service := activityService(repo, spaces, &activityAuditStub{})

	_, err := service.Create(context.Background(), activityActor("space-1", "member-1", "activities:create"), dto.ActivityCreateInput{Kind: "note", Note: "missing time"})
	if err == nil {
		t.Fatal("missing occurred_at was accepted")
	}
	if repo.created != nil {
		t.Fatal("invalid activity was persisted")
	}
}

func TestUpdateActivityOwnerCanPatchOwnActivity(t *testing.T) {
	activity := &domainactivity.Activity{ID: "activity-1", SpaceID: "space-1", CreatedByMemberID: "member-1", Kind: "note", Note: "old"}
	repo := &activityRepositoryStub{found: activity}
	spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{{ID: "member-1", SpaceID: "space-1", UserID: "user-1", RoleName: "space_owner", Status: domainspace.StatusActive}}}
	service := activityService(repo, spaces, &activityAuditStub{})
	actor := activityActor("space-1", "member-1", "activities:update")
	actor.RoleName = "space_owner"
	note := "new"

	got, err := service.Update(context.Background(), actor, "space-1", "activity-1", dto.ActivityUpdateInput{Note: &note})
	if err != nil {
		t.Fatalf("update activity: %v", err)
	}
	if !repo.updated || repo.updateID != "activity-1" || repo.update.Note == nil || *repo.update.Note != note || got == nil || got.Note != note {
		t.Fatalf("update=%#v result=%#v", repo, got)
	}
}

func TestUpdateActivityMemberCannotMutateAnotherMemberActivity(t *testing.T) {
	repo := &activityRepositoryStub{found: &domainactivity.Activity{ID: "activity-1", SpaceID: "space-1", CreatedByMemberID: "member-2", Kind: "note", Note: "old"}}
	spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{
		{ID: "member-1", SpaceID: "space-1", UserID: "user-1", RoleName: "space_member", Status: domainspace.StatusActive},
		{ID: "member-2", SpaceID: "space-1", UserID: "user-2", RoleName: "space_member", Status: domainspace.StatusActive},
	}}
	service := activityService(repo, spaces, &activityAuditStub{})
	actor := activityActor("space-1", "member-1", "activities:update")
	actor.RoleName = "space_member"
	note := "nope"

	_, err := service.Update(context.Background(), actor, "space-1", "activity-1", dto.ActivityUpdateInput{Note: &note})
	if !errors.Is(err, authorization.ErrForbidden) {
		t.Fatalf("error = %v, want forbidden", err)
	}
	if repo.updated {
		t.Fatal("unauthorized member updated activity")
	}
}

func TestUpdateSpaceEditorCanPatchAnotherMembersActivity(t *testing.T) {
	repo := &activityRepositoryStub{found: &domainactivity.Activity{ID: "activity-1", SpaceID: "space-1", CreatedByMemberID: "member-2", Kind: "note", Note: "old"}}
	spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{
		{ID: "member-1", SpaceID: "space-1", UserID: "user-1", RoleName: testSpaceEditorRole, Status: domainspace.StatusActive},
		{ID: "member-2", SpaceID: "space-1", UserID: "user-2", RoleName: "space_member", Status: domainspace.StatusActive},
	}}
	service := activityService(repo, spaces, &activityAuditStub{})
	actor := activityActor("space-1", "member-1", "activities:update")
	note := "updated by editor"

	got, err := service.Update(context.Background(), actor, "space-1", "activity-1", dto.ActivityUpdateInput{Note: &note})
	if err != nil {
		t.Fatalf("update another member's activity: %v", err)
	}
	if !repo.updated || repo.update.Note == nil || *repo.update.Note != note || got == nil || got.Note != note {
		t.Fatalf("update=%#v result=%#v", repo, got)
	}
}

func TestDeleteSpaceEditorCanDeleteOwnActivity(t *testing.T) {
	repo := &activityRepositoryStub{found: &domainactivity.Activity{ID: "activity-1", SpaceID: "space-1", CreatedByMemberID: "member-1", Kind: "note", Note: "own"}}
	spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{{
		ID: "member-1", SpaceID: "space-1", UserID: "user-1", RoleName: testSpaceEditorRole, Status: domainspace.StatusActive,
	}}}
	service := activityService(repo, spaces, &activityAuditStub{})
	actor := activityActor("space-1", "member-1", "activities:delete")

	if _, err := service.Delete(context.Background(), actor, "space-1", "activity-1"); err != nil {
		t.Fatalf("delete own activity: %v", err)
	}
	if !repo.deleted {
		t.Fatal("editor could not delete own activity")
	}
}

func TestDeleteSpaceEditorCannotDeleteAnotherMembersActivity(t *testing.T) {
	repo := &activityRepositoryStub{found: &domainactivity.Activity{ID: "activity-1", SpaceID: "space-1", CreatedByMemberID: "member-2", Kind: "note", Note: "other"}}
	spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{{
		ID: "member-1", SpaceID: "space-1", UserID: "user-1", RoleName: testSpaceEditorRole, Status: domainspace.StatusActive,
	}}}
	service := activityService(repo, spaces, &activityAuditStub{})
	actor := activityActor("space-1", "member-1", "activities:delete")

	_, err := service.Delete(context.Background(), actor, "space-1", "activity-1")
	if !errors.Is(err, authorization.ErrForbidden) {
		t.Fatalf("delete error = %v, want forbidden", err)
	}
	if repo.deleted {
		t.Fatal("editor deleted another member's activity")
	}
}

func TestDeleteActivityOwnerSoftDeletesActivity(t *testing.T) {
	repo := &activityRepositoryStub{found: &domainactivity.Activity{ID: "activity-1", SpaceID: "space-1", CreatedByMemberID: "member-1", Kind: "note", Note: "old"}}
	spaces := &activitySpaceRepositoryStub{members: []domainspace.ResolvedMembership{{ID: "member-1", SpaceID: "space-1", UserID: "user-1", RoleName: "space_admin", Status: domainspace.StatusActive}}}
	service := activityService(repo, spaces, &activityAuditStub{})
	actor := activityActor("space-1", "member-1", "activities:delete")
	actor.RoleName = "space_admin"

	got, err := service.Delete(context.Background(), actor, "space-1", "activity-1")
	if err != nil {
		t.Fatalf("delete activity: %v", err)
	}
	if !repo.deleted || repo.deleteID != "activity-1" || got == nil || !got.DeletedAt.Valid {
		t.Fatalf("delete=%#v result=%#v", repo, got)
	}
}

var _ interfaceactivity.RepoActivityInterface = (*activityRepositoryStub)(nil)
