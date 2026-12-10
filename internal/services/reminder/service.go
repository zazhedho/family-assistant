package servicereminder

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	domainaudit "family-assistant/internal/domain/audit"
	domainauthorization "family-assistant/internal/domain/authorization"
	domainidentity "family-assistant/internal/domain/identity"
	domainreminder "family-assistant/internal/domain/reminder"
	domainspace "family-assistant/internal/domain/space"
	"family-assistant/internal/dto"
	interfaceauthorization "family-assistant/internal/interfaces/authorization"
	interfacereminder "family-assistant/internal/interfaces/reminder"
	interfacespace "family-assistant/internal/interfaces/space"
	"family-assistant/internal/services/authorization"
	"family-assistant/pkg/logger"
	"gorm.io/gorm"
)

const (
	createPermission    = "reminders:create"
	listPermission      = "reminders:list"
	updatePermission    = "reminders:update"
	deletePermission    = "reminders:delete"
	completePermission  = "reminders:complete"
	spaceEditorRoleName = "space_editor"
	requiredReason      = "is required"
)

var ErrConflict = errors.New("conflict")

type auditStorer interface {
	Store(context.Context, domainaudit.AuditEvent) error
}

type service struct {
	reminders interfacereminder.RepoReminderInterface
	spaces    interfacespace.RepoSpaceInterface
	authorize interfaceauthorization.Authorizer
	audit     auditStorer
	index     interfacereminder.ReminderIndexWriter
}

func NewReminderService(reminders interfacereminder.RepoReminderInterface, spaces interfacespace.RepoSpaceInterface, authorize interfaceauthorization.Authorizer, audit auditStorer, index interfacereminder.ReminderIndexWriter) interfacereminder.ServiceReminderInterface {
	return &service{reminders: reminders, spaces: spaces, authorize: authorize, audit: audit, index: index}
}

func (s *service) Create(ctx context.Context, actor domainidentity.ActorContext, input dto.ReminderCreateInput) (*domainreminder.Reminder, error) {
	result, err := s.CreateReplacing(ctx, actor, input)
	if err != nil {
		return nil, err
	}
	return result.Reminder, nil
}

func (s *service) CreateReplacing(ctx context.Context, actor domainidentity.ActorContext, input dto.ReminderCreateInput) (result domainreminder.ReplaceResult, err error) {
	spaceID := strings.TrimSpace(input.Space)
	if spaceID == "" {
		spaceID = strings.TrimSpace(actor.SpaceID)
	}
	defer func() {
		if err == nil {
			return
		}
		ownerID := strings.TrimSpace(actor.MemberID)
		resourceID := ""
		if result.Reminder != nil {
			ownerID = strings.TrimSpace(result.Reminder.CreatedByMemberID)
			resourceID = strings.TrimSpace(result.Reminder.ID)
		}
		event := auditEvent(actor, domainaudit.ActionCreate, spaceID, resourceID, ownerID, domainaudit.StatusFailed, nil)
		event.ErrorMessage = failureCategory(err)
		s.writeAudit(ctx, event)
	}()

	deliveryProvider, deliveryTarget, replaceKey, err := validateCreateInput(input)
	if err != nil {
		return domainreminder.ReplaceResult{}, err
	}
	if input.AssigneeMemberID, err = s.authorizeCreateMembers(ctx, actor, spaceID, input.AssigneeMemberID); err != nil {
		return domainreminder.ReplaceResult{}, err
	}

	created := &domainreminder.Reminder{
		SpaceID:           spaceID,
		CreatedByMemberID: strings.TrimSpace(actor.MemberID),
		AssigneeMemberID:  input.AssigneeMemberID,
		Title:             strings.TrimSpace(input.Title),
		Description:       input.Description,
		ScheduledAt:       input.ScheduledAt,
		Status:            domainreminder.StatusPending,
		DeliveryProvider:  deliveryProvider,
		DeliveryTarget:    deliveryTarget,
		ReplaceKey:        replaceKey,
	}
	now := time.Now().UTC()
	result, err = s.reminders.CreateReplacing(ctx, created, now)
	if err != nil {
		if errors.Is(err, domainreminder.ErrReplaceKeyConflict) {
			return domainreminder.ReplaceResult{}, ErrConflict
		}
		return domainreminder.ReplaceResult{}, err
	}
	markReplacedAndCompleted(&result, now)
	s.recordCreateReplacing(ctx, actor, result, created, replaceKey)
	return result, nil
}

// validateCreateInput checks the required fields and returns the normalized
// delivery provider, target and replace key.
func validateCreateInput(input dto.ReminderCreateInput) (provider, target string, replaceKey *string, err error) {
	if strings.TrimSpace(input.Title) == "" {
		return "", "", nil, &authorization.ValidationError{Field: "title", Reason: requiredReason}
	}
	if input.ScheduledAt.IsZero() {
		return "", "", nil, &authorization.ValidationError{Field: "scheduled_at", Reason: requiredReason}
	}
	provider = strings.ToLower(strings.TrimSpace(input.DeliveryProvider))
	target = strings.TrimSpace(input.DeliveryTarget)
	if (provider == "") != (target == "") {
		return "", "", nil, &authorization.ValidationError{Field: "delivery_target", Reason: "provider and target are required together"}
	}
	replaceKey, keyErr := domainreminder.NormalizeReplaceKey(input.ReplaceKey)
	if keyErr != nil {
		return "", "", nil, &authorization.ValidationError{Field: "replace_key", Reason: "must be at most 128 characters"}
	}
	return provider, target, replaceKey, nil
}

// authorizeCreateMembers checks create permission and membership, and returns
// the trimmed assignee id when one was given.
func (s *service) authorizeCreateMembers(ctx context.Context, actor domainidentity.ActorContext, spaceID string, assignee *string) (*string, error) {
	if err := s.authorize.Authorize(ctx, actor, createPermission, domainauthorization.Resource{SpaceID: spaceID}); err != nil {
		return nil, err
	}
	members, err := s.spaces.ListActiveMembers(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	if !hasMember(members, actor.MemberID, actor.UserID) {
		return nil, authorization.ErrNotFound
	}
	if assignee == nil {
		return nil, nil
	}
	assigneeID := strings.TrimSpace(*assignee)
	if !hasMemberID(members, assigneeID) {
		return nil, authorization.ErrNotFound
	}
	return &assigneeID, nil
}

// markReplacedAndCompleted reflects the cancellation and completion on the
// pre-update copies the repository returns, so callers see the stored state.
func markReplacedAndCompleted(result *domainreminder.ReplaceResult, now time.Time) {
	for i := range result.Replaced {
		result.Replaced[i].Status = domainreminder.StatusCancelled
		result.Replaced[i].UpdatedAt = now
		result.Replaced[i].DeletedAt = gorm.DeletedAt{Time: now, Valid: true}
	}
	// Like replacement, superseding needs only create permission, not canComplete, so
	// any member can close a sent reminder of the same key created by someone else.
	for i := range result.Completed {
		completedAt := now
		result.Completed[i].Status = domainreminder.StatusCompleted
		result.Completed[i].CompletedAt = &completedAt
		result.Completed[i].UpdatedAt = now
	}
}

// recordCreateReplacing updates the index and audits the create, the replaced
// reminders and the superseded ones.
func (s *service) recordCreateReplacing(ctx context.Context, actor domainidentity.ActorContext, result domainreminder.ReplaceResult, created *domainreminder.Reminder, replaceKey *string) {
	if result.Outcome != domainreminder.ReplaceOutcomeKeptExisting {
		s.indexReminder(ctx, result.Reminder)
	}
	for _, replaced := range result.Replaced {
		s.removeReminderFromIndex(ctx, replaced.ID)
	}
	if result.Outcome != domainreminder.ReplaceOutcomeKeptExisting {
		resource := result.Reminder
		if resource == nil {
			resource = created
		}
		s.writeAudit(ctx, auditEvent(actor, domainaudit.ActionCreate, resource.SpaceID, resource.ID, resource.CreatedByMemberID, domainaudit.StatusSuccess, nil))
	}
	for _, replaced := range result.Replaced {
		s.writeAudit(ctx, auditEvent(actor, domainaudit.ActionDelete, replaced.SpaceID, replaced.ID, replaced.CreatedByMemberID, domainaudit.StatusSuccess, replaceMetadata("replaced", "replaced_by_reminder_id", result.Reminder, replaceKey)))
	}
	for _, completed := range result.Completed {
		s.writeAudit(ctx, auditEvent(actor, domainaudit.ActionUpdate, completed.SpaceID, completed.ID, completed.CreatedByMemberID, domainaudit.StatusSuccess, replaceMetadata("superseded", "superseded_by_reminder_id", result.Reminder, replaceKey)))
	}
}

func replaceMetadata(reason, byKey string, by *domainreminder.Reminder, replaceKey *string) map[string]any {
	metadata := map[string]any{"reason": reason}
	if by != nil {
		metadata[byKey] = by.ID
	}
	if replaceKey != nil {
		metadata["replace_key"] = *replaceKey
	}
	return metadata
}

func (s *service) List(ctx context.Context, actor domainidentity.ActorContext, input dto.ReminderListInput) (result []domainreminder.Reminder, err error) {
	spaceID := strings.TrimSpace(input.Space)
	if spaceID == "" {
		spaceID = strings.TrimSpace(actor.SpaceID)
	}
	defer func() {
		if err == nil {
			return
		}
		event := auditEvent(actor, "list", spaceID, "", actor.MemberID, domainaudit.StatusFailed, nil)
		event.ErrorMessage = failureCategory(err)
		s.writeAudit(ctx, event)
	}()
	if err := s.authorize.Authorize(ctx, actor, listPermission, domainauthorization.Resource{SpaceID: spaceID}); err != nil {
		return nil, err
	}
	members, err := s.spaces.ListActiveMembers(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	if !hasMember(members, actor.MemberID, actor.UserID) {
		return nil, authorization.ErrNotFound
	}
	result, err = s.reminders.List(ctx, domainreminder.ListFilter{SpaceID: spaceID, Status: input.Status, From: input.From, To: input.To})
	if err != nil {
		return nil, err
	}
	s.writeAudit(ctx, auditEvent(actor, "list", spaceID, "", actor.MemberID, domainaudit.StatusSuccess, nil))
	return result, nil
}

func (s *service) Complete(ctx context.Context, actor domainidentity.ActorContext, spaceID, reminderID string) (result *domainreminder.Reminder, err error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		spaceID = strings.TrimSpace(actor.SpaceID)
	}
	reminderID = strings.TrimSpace(reminderID)
	defer func() {
		if err == nil {
			return
		}
		ownerID := strings.TrimSpace(actor.MemberID)
		if result != nil {
			ownerID = strings.TrimSpace(result.CreatedByMemberID)
		}
		event := auditEvent(actor, domainaudit.ActionUpdate, spaceID, reminderID, ownerID, domainaudit.StatusFailed, nil)
		event.ErrorMessage = failureCategory(err)
		s.writeAudit(ctx, event)
	}()
	if err := s.authorize.Authorize(ctx, actor, completePermission, domainauthorization.Resource{SpaceID: spaceID}); err != nil {
		return nil, err
	}
	members, err := s.spaces.ListActiveMembers(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	actorMember := activeMember(members, actor.MemberID, actor.UserID)
	if actorMember == nil {
		return nil, authorization.ErrNotFound
	}
	reminder, err := s.reminders.FindByIDInSpace(ctx, spaceID, reminderID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, authorization.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if reminder == nil {
		return nil, authorization.ErrNotFound
	}
	if !canComplete(actorMember.RoleName, actorMember.ID, reminder) {
		return nil, authorization.ErrForbidden
	}
	if reminder.Status != domainreminder.StatusPending && reminder.Status != domainreminder.StatusSent {
		return nil, ErrConflict
	}
	now := time.Now().UTC()
	if err := s.reminders.CompleteUnfinished(ctx, spaceID, reminderID, now); err != nil {
		if errors.Is(err, domainreminder.ErrStatusConflict) {
			return nil, ErrConflict
		}
		return nil, err
	}
	s.removeReminderFromIndex(ctx, reminderID)
	reminder.Status = domainreminder.StatusCompleted
	reminder.CompletedAt = &now
	result = reminder
	s.writeAudit(ctx, auditEvent(actor, domainaudit.ActionUpdate, spaceID, reminder.ID, reminder.CreatedByMemberID, domainaudit.StatusSuccess, nil))
	return result, nil
}

func (s *service) Update(ctx context.Context, actor domainidentity.ActorContext, spaceID, reminderID string, input dto.ReminderUpdateInput) (result *domainreminder.Reminder, err error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		spaceID = strings.TrimSpace(actor.SpaceID)
	}
	reminderID = strings.TrimSpace(reminderID)
	defer func() {
		if err == nil {
			return
		}
		ownerID := strings.TrimSpace(actor.MemberID)
		if result != nil {
			ownerID = strings.TrimSpace(result.CreatedByMemberID)
		}
		event := auditEvent(actor, domainaudit.ActionUpdate, spaceID, reminderID, ownerID, domainaudit.StatusFailed, nil)
		event.ErrorMessage = failureCategory(err)
		s.writeAudit(ctx, event)
	}()

	if err := s.authorize.Authorize(ctx, actor, updatePermission, domainauthorization.Resource{SpaceID: spaceID}); err != nil {
		return nil, err
	}
	members, err := s.spaces.ListActiveMembers(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	actorMember := activeMember(members, actor.MemberID, actor.UserID)
	if actorMember == nil {
		return nil, authorization.ErrNotFound
	}
	reminder, err := s.reminders.FindByIDInSpace(ctx, spaceID, reminderID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, authorization.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if reminder == nil {
		return nil, authorization.ErrNotFound
	}
	if !canUpdateReminder(actorMember.RoleName) {
		return nil, authorization.ErrForbidden
	}
	if reminder.Status != domainreminder.StatusPending {
		return nil, ErrConflict
	}
	fields, err := reminderUpdateFields(input, members)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if err := s.reminders.UpdatePending(ctx, spaceID, reminderID, fields, now); err != nil {
		if errors.Is(err, domainreminder.ErrStatusConflict) {
			return nil, ErrConflict
		}
		return nil, err
	}
	applyReminderUpdate(reminder, fields, now)
	if fields.ScheduledAt != nil {
		s.indexReminder(ctx, reminder)
	}
	result = reminder
	s.writeAudit(ctx, auditEvent(actor, domainaudit.ActionUpdate, spaceID, reminder.ID, reminder.CreatedByMemberID, domainaudit.StatusSuccess, nil))
	return result, nil
}

func (s *service) Delete(ctx context.Context, actor domainidentity.ActorContext, spaceID, reminderID string) (result *domainreminder.Reminder, err error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		spaceID = strings.TrimSpace(actor.SpaceID)
	}
	reminderID = strings.TrimSpace(reminderID)
	defer func() {
		if err == nil {
			return
		}
		ownerID := strings.TrimSpace(actor.MemberID)
		if result != nil {
			ownerID = strings.TrimSpace(result.CreatedByMemberID)
		}
		event := auditEvent(actor, domainaudit.ActionDelete, spaceID, reminderID, ownerID, domainaudit.StatusFailed, nil)
		event.ErrorMessage = failureCategory(err)
		s.writeAudit(ctx, event)
	}()

	if err := s.authorize.Authorize(ctx, actor, deletePermission, domainauthorization.Resource{SpaceID: spaceID}); err != nil {
		return nil, err
	}
	members, err := s.spaces.ListActiveMembers(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	actorMember := activeMember(members, actor.MemberID, actor.UserID)
	if actorMember == nil {
		return nil, authorization.ErrNotFound
	}
	reminder, err := s.reminders.FindByIDInSpace(ctx, spaceID, reminderID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, authorization.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if reminder == nil {
		return nil, authorization.ErrNotFound
	}
	if !canDeleteReminder(actorMember.RoleName) {
		return nil, authorization.ErrForbidden
	}
	status := reminder.Status
	if status == domainreminder.StatusPending {
		status = domainreminder.StatusCancelled
	}
	now := time.Now().UTC()
	if err := s.reminders.SoftDelete(ctx, spaceID, reminderID, status, now); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, authorization.ErrNotFound
		}
		return nil, err
	}
	s.removeReminderFromIndex(ctx, reminderID)
	reminder.Status = status
	reminder.UpdatedAt = now
	reminder.DeletedAt = gorm.DeletedAt{Time: now, Valid: true}
	result = reminder
	s.writeAudit(ctx, auditEvent(actor, domainaudit.ActionDelete, spaceID, reminder.ID, reminder.CreatedByMemberID, domainaudit.StatusSuccess, nil))
	return result, nil
}

func reminderUpdateFields(input dto.ReminderUpdateInput, members []domainspace.ResolvedMembership) (domainreminder.UpdateFields, error) {
	fields := domainreminder.UpdateFields{}
	if input.Title != nil {
		title := strings.TrimSpace(*input.Title)
		if title == "" {
			return fields, &authorization.ValidationError{Field: "title", Reason: requiredReason}
		}
		fields.Title = &title
	}
	if input.Description != nil {
		description := strings.TrimSpace(*input.Description)
		fields.Description = &description
	}
	if input.ScheduledAt != nil {
		if input.ScheduledAt.IsZero() {
			return fields, &authorization.ValidationError{Field: "scheduled_at", Reason: requiredReason}
		}
		scheduledAt := input.ScheduledAt.UTC()
		fields.ScheduledAt = &scheduledAt
	}
	if input.ClearAssignee && input.AssigneeMemberID != nil {
		return fields, &authorization.ValidationError{Field: "assignee_member_id", Reason: "cannot be set while clear_assignee is true"}
	}
	if input.AssigneeMemberID != nil {
		assigneeID := strings.TrimSpace(*input.AssigneeMemberID)
		if !hasMemberID(members, assigneeID) {
			return fields, authorization.ErrNotFound
		}
		fields.AssigneeMemberID = &assigneeID
	}
	fields.ClearAssignee = input.ClearAssignee
	if fields.Title == nil && fields.Description == nil && fields.ScheduledAt == nil && fields.AssigneeMemberID == nil && !fields.ClearAssignee {
		return fields, &authorization.ValidationError{Field: "update", Reason: "at least one field is required"}
	}
	return fields, nil
}

func applyReminderUpdate(reminder *domainreminder.Reminder, fields domainreminder.UpdateFields, updatedAt time.Time) {
	if fields.Title != nil {
		reminder.Title = *fields.Title
	}
	if fields.Description != nil {
		reminder.Description = *fields.Description
	}
	if fields.ScheduledAt != nil {
		reminder.ScheduledAt = *fields.ScheduledAt
	}
	if fields.ClearAssignee {
		reminder.AssigneeMemberID = nil
	} else if fields.AssigneeMemberID != nil {
		reminder.AssigneeMemberID = fields.AssigneeMemberID
	}
	reminder.UpdatedAt = updatedAt
}

func hasMember(members []domainspace.ResolvedMembership, memberID, userID string) bool {
	memberID = strings.TrimSpace(memberID)
	if memberID != "" {
		return hasMemberID(members, memberID)
	}
	for _, member := range members {
		if strings.TrimSpace(member.Status) == domainspace.StatusActive && strings.TrimSpace(member.UserID) == strings.TrimSpace(userID) {
			return true
		}
	}
	return false
}

func hasMemberID(members []domainspace.ResolvedMembership, memberID string) bool {
	for _, member := range members {
		if strings.TrimSpace(member.Status) == domainspace.StatusActive && strings.TrimSpace(member.ID) == memberID {
			return true
		}
	}
	return false
}

func activeMember(members []domainspace.ResolvedMembership, memberID, userID string) *domainspace.ResolvedMembership {
	memberID = strings.TrimSpace(memberID)
	for i := range members {
		member := &members[i]
		if strings.TrimSpace(member.Status) != domainspace.StatusActive {
			continue
		}
		if (memberID != "" && strings.TrimSpace(member.ID) == memberID) || (memberID == "" && strings.TrimSpace(member.UserID) == strings.TrimSpace(userID)) {
			return member
		}
	}
	return nil
}

func canComplete(role, memberID string, reminder *domainreminder.Reminder) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "space_owner", "space_admin":
		return true
	case "space_member", spaceEditorRoleName:
		if strings.TrimSpace(reminder.CreatedByMemberID) == strings.TrimSpace(memberID) {
			return true
		}
		return reminder.AssigneeMemberID != nil && strings.TrimSpace(*reminder.AssigneeMemberID) == strings.TrimSpace(memberID)
	default:
		return false
	}
}

func canUpdateReminder(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "space_owner", "space_admin", spaceEditorRoleName:
		return true
	default:
		return false
	}
}

func canDeleteReminder(role string) bool {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "space_owner", "space_admin":
		return true
	default:
		return false
	}
}

func auditEvent(actor domainidentity.ActorContext, action, spaceID, resourceID, ownerID, status string, metadata map[string]any) domainaudit.AuditEvent {
	if metadata == nil {
		metadata = make(map[string]any, 2)
	}
	metadata["space_id"] = strings.TrimSpace(spaceID)
	actorUserID := strings.TrimSpace(actor.UserID)
	actorRole := strings.TrimSpace(actor.RoleName)
	initiatorUserID := strings.TrimSpace(actor.InitiatorUserID)
	if initiatorUserID != "" {
		actorUserID = initiatorUserID
		if subjectUserID := strings.TrimSpace(actor.UserID); subjectUserID != "" && subjectUserID != initiatorUserID {
			metadata["subject_user_id"] = subjectUserID
		}
	}
	if initiatorRole := strings.TrimSpace(actor.InitiatorRoleName); initiatorRole != "" {
		actorRole = initiatorRole
	}
	profile := strings.TrimSpace(actor.ExternalID)
	return domainaudit.AuditEvent{
		ActorUserID:           actorUserID,
		ActorMemberID:         strings.TrimSpace(actor.MemberID),
		ResourceOwnerMemberID: strings.TrimSpace(ownerID),
		Source:                auditSource(actor.Source),
		Channel:               strings.TrimSpace(actor.Channel),
		AgentProfile:          profile,
		ActorRole:             actorRole,
		Action:                action,
		Resource:              "reminder",
		ResourceID:            strings.TrimSpace(resourceID),
		Status:                status,
		Metadata:              metadata,
	}
}

func (s *service) writeAudit(ctx context.Context, event domainaudit.AuditEvent) {
	if s.audit != nil {
		_ = s.audit.Store(ctx, event)
	}
}

func (s *service) indexReminder(ctx context.Context, reminder *domainreminder.Reminder) {
	if s.index == nil || reminder == nil {
		return
	}
	if err := s.index.Upsert(ctx, reminder.ID, reminder.ScheduledAt); err != nil {
		logger.WriteLog(logger.LogLevelError, fmt.Sprintf("reminder due index upsert failed: %v", err))
	}
}

func (s *service) removeReminderFromIndex(ctx context.Context, reminderID string) {
	if s.index == nil {
		return
	}
	if err := s.index.Remove(ctx, reminderID); err != nil {
		logger.WriteLog(logger.LogLevelError, fmt.Sprintf("reminder due index removal failed: %v", err))
	}
}

func auditSource(source string) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "mcp", "http":
		return strings.ToLower(strings.TrimSpace(source))
	default:
		return "unknown"
	}
}

func failureCategory(err error) string {
	var validationErr *authorization.ValidationError
	switch {
	case errors.As(err, &validationErr), errors.Is(err, authorization.ErrInvalidResource):
		return "validation"
	case errors.Is(err, authorization.ErrForbidden):
		return "forbidden"
	case errors.Is(err, authorization.ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrConflict), errors.Is(err, domainreminder.ErrStatusConflict):
		return "conflict"
	default:
		return "internal"
	}
}
