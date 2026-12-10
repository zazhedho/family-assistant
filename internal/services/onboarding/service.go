package serviceonboarding

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	domainaudit "family-assistant/internal/domain/audit"
	domainidentity "family-assistant/internal/domain/identity"
	domainonboarding "family-assistant/internal/domain/onboarding"
	domainspace "family-assistant/internal/domain/space"
	domainuser "family-assistant/internal/domain/user"
	"family-assistant/internal/dto"
	interfaceonboarding "family-assistant/internal/interfaces/onboarding"
	serviceidentity "family-assistant/internal/services/identity"
	"family-assistant/pkg/config"
	"family-assistant/utils"
)

const (
	StatusCreated  = "created"
	StatusExisting = "existing"
)

type Service struct {
	repository interfaceonboarding.RepoOnboardingInterface
	roles      interfaceonboarding.RoleFinder
	audit      interfaceonboarding.AuditStore
	now        func() time.Time
}

func NewService(repository interfaceonboarding.RepoOnboardingInterface, roles interfaceonboarding.RoleFinder, audit interfaceonboarding.AuditStore) *Service {
	return &Service{
		repository: repository,
		roles:      roles,
		audit:      audit,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) Register(ctx context.Context, input dto.AccountRegistrationInput) (dto.AccountRegistrationResult, error) {
	provider := domainidentity.NormalizeProvider(input.Provider)
	externalID := strings.TrimSpace(input.ExternalID)
	channel := strings.TrimSpace(input.Channel)
	if provider == "" || externalID == "" {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, serviceidentity.ErrUnauthenticated)
	}
	if !input.Consent {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, &serviceidentity.ValidationError{Field: "consent", Reason: "is required"})
	}

	name, err := normalizeAccountName(input.Name)
	if err != nil {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, err)
	}
	birthDate, err := parseBirthDate(input.BirthDate, s.now().UTC())
	if err != nil {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, err)
	}
	if s.repository == nil {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, errors.New("onboarding repository is not configured"))
	}

	existing, err := s.repository.FindByExternalIdentity(ctx, provider, externalID)
	if err == nil {
		if strings.TrimSpace(existing.UserID) == "" || strings.TrimSpace(existing.SpaceID) == "" {
			return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, errors.New("existing account is not configured"))
		}
		return dto.AccountRegistrationResult{Status: StatusExisting, UserID: existing.UserID, SpaceID: existing.SpaceID}, nil
	}
	if !errors.Is(err, domainidentity.ErrIdentityNotFound) {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, err)
	}
	viewerRoleID, ownerRoleID, err := s.registrationRoleIDs(ctx)
	if err != nil {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, err)
	}

	registration := s.newRegistration(name, birthDate, provider, externalID, whatsappPhone(provider, channel, externalID), viewerRoleID, ownerRoleID)
	return s.persistRegistration(ctx, channel, provider, externalID, registration)
}

func (s *Service) registrationRoleIDs(ctx context.Context) (viewerID, ownerID string, err error) {
	if s.roles == nil {
		return "", "", errors.New("onboarding roles are not configured")
	}
	viewer, err := s.roles.GetByName(ctx, utils.RoleViewer)
	if err != nil || strings.TrimSpace(viewer.Id) == "" {
		return "", "", errors.New("role viewer is not configured")
	}
	owner, err := s.roles.GetByName(ctx, "space_owner")
	if err != nil || strings.TrimSpace(owner.Id) == "" {
		return "", "", errors.New("role space_owner is not configured")
	}
	return viewer.Id, owner.Id, nil
}

// persistRegistration stores the registration; if a concurrent registration of
// the same identity won the race, it returns that account instead.
func (s *Service) persistRegistration(ctx context.Context, channel, provider, externalID string, registration domainonboarding.Registration) (dto.AccountRegistrationResult, error) {
	if err := s.repository.Create(ctx, registration); err != nil {
		if errors.Is(err, domainidentity.ErrIdentityConflict) {
			winner, findErr := s.repository.FindByExternalIdentity(ctx, provider, externalID)
			if findErr == nil && strings.TrimSpace(winner.UserID) != "" && strings.TrimSpace(winner.SpaceID) != "" {
				return dto.AccountRegistrationResult{Status: StatusExisting, UserID: winner.UserID, SpaceID: winner.SpaceID}, nil
			}
		}
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, err)
	}
	s.success(ctx, channel, provider, registration.User.Id)
	return dto.AccountRegistrationResult{Status: StatusCreated, UserID: registration.User.Id, SpaceID: registration.Space.ID}, nil
}

func (s *Service) LinkExisting(ctx context.Context, input dto.AccountLinkInput) (dto.AccountRegistrationResult, error) {
	provider := domainidentity.NormalizeProvider(input.Provider)
	externalID := strings.TrimSpace(input.ExternalID)
	channel := strings.TrimSpace(input.Channel)
	if provider == "" || externalID == "" {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, serviceidentity.ErrUnauthenticated)
	}
	phone := whatsappPhone(provider, channel, externalID)
	if phone == "" {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, domainidentity.ErrIdentityNotFound)
	}
	if s.repository == nil {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, errors.New("onboarding repository is not configured"))
	}

	account, err := s.repository.FindByExternalIdentity(ctx, provider, externalID)
	if err == nil {
		return existingAccountResult(account, func() { s.success(ctx, channel, provider, account.UserID) })
	}
	if !errors.Is(err, domainidentity.ErrIdentityNotFound) {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, err)
	}

	account, err = s.repository.FindByPhone(ctx, phone)
	if err != nil {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, err)
	}
	if strings.TrimSpace(account.UserID) == "" || strings.TrimSpace(account.SpaceID) == "" {
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, domainidentity.ErrIdentityNotFound)
	}
	now := s.now().UTC()
	identity := domainidentity.ExternalIdentity{
		ID:         utils.CreateUUID(),
		UserID:     account.UserID,
		Provider:   provider,
		ExternalID: externalID,
		Status:     domainidentity.StatusActive,
		VerifiedAt: now,
		Metadata:   map[string]any{},
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := s.repository.LinkExternalIdentity(ctx, identity); err != nil {
		if errors.Is(err, domainidentity.ErrIdentityConflict) {
			winner, findErr := s.repository.FindByExternalIdentity(ctx, provider, externalID)
			if findErr == nil {
				return existingAccountResult(winner, func() { s.success(ctx, channel, provider, winner.UserID) })
			}
		}
		return dto.AccountRegistrationResult{}, s.fail(ctx, channel, provider, err)
	}
	s.success(ctx, channel, provider, account.UserID)
	return dto.AccountRegistrationResult{Status: StatusExisting, UserID: account.UserID, SpaceID: account.SpaceID}, nil
}

func existingAccountResult(account domainonboarding.AccountRef, onSuccess func()) (dto.AccountRegistrationResult, error) {
	if strings.TrimSpace(account.UserID) == "" || strings.TrimSpace(account.SpaceID) == "" {
		return dto.AccountRegistrationResult{}, domainidentity.ErrIdentityNotFound
	}
	onSuccess()
	return dto.AccountRegistrationResult{Status: StatusExisting, UserID: account.UserID, SpaceID: account.SpaceID}, nil
}

func parseBirthDate(raw string, now time.Time) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, &serviceidentity.ValidationError{Field: "birth_date", Reason: "is required"}
	}
	birthDate, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return nil, &serviceidentity.ValidationError{Field: "birth_date", Reason: "must use YYYY-MM-DD"}
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if birthDate.After(today) {
		return nil, &serviceidentity.ValidationError{Field: "birth_date", Reason: "cannot be in the future"}
	}
	if config.AgeOn(birthDate, today) < config.LoadMinimumIndependentAccountAge() {
		return nil, &serviceidentity.ValidationError{
			Field:  "birth_date",
			Reason: fmt.Sprintf("must be at least %d years old", config.LoadMinimumIndependentAccountAge()),
		}
	}
	return &birthDate, nil
}

func (s *Service) newRegistration(name string, birthDate *time.Time, provider, externalID, phone, viewerRoleID, ownerRoleID string) domainonboarding.Registration {
	now := s.now().UTC()
	userID := utils.CreateUUID()
	spaceID := utils.CreateUUID()
	viewerRoleID = strings.TrimSpace(viewerRoleID)
	// A WhatsApp-delivered phone is proven by the signed channel identity, so it is verified at registration.
	var phoneVerifiedAt *time.Time
	if strings.TrimSpace(phone) != "" {
		phoneVerifiedAt = &now
	}
	registration := domainonboarding.Registration{
		User: domainuser.Users{
			Id:                    userID,
			Name:                  name,
			Phone:                 phone,
			PhoneVerifiedAt:       phoneVerifiedAt,
			Role:                  utils.RoleViewer,
			RoleId:                &viewerRoleID,
			LoginProvider:         provider,
			Metadata:              map[string]any{},
			BirthDate:             birthDate,
			AgeVerificationMethod: "self_declared",
			AgeVerifiedAt:         &now,
			PersonalSpaceID:       spaceID,
			CreatedAt:             now,
		},
		Space: domainspace.Space{
			ID:              spaceID,
			Name:            name + "'s Space",
			Type:            domainspace.TypePersonal,
			Category:        domainspace.CategoryPersonal,
			Status:          domainspace.StatusActive,
			CreatedByUserID: userID,
			CreatedAt:       now,
		},
		Member: domainspace.Member{
			ID:        utils.CreateUUID(),
			SpaceID:   spaceID,
			UserID:    userID,
			RoleID:    strings.TrimSpace(ownerRoleID),
			Status:    domainspace.StatusActive,
			CreatedAt: now,
		},
		Identity: domainidentity.ExternalIdentity{
			ID:         utils.CreateUUID(),
			UserID:     userID,
			Provider:   provider,
			ExternalID: externalID,
			Status:     domainidentity.StatusActive,
			VerifiedAt: now,
			Metadata:   map[string]any{},
			CreatedAt:  now,
			UpdatedAt:  now,
		},
	}
	return registration
}

func whatsappPhone(provider, channel, externalID string) string {
	if provider != domainidentity.ProviderHermes {
		return ""
	}
	channel = strings.ToLower(strings.TrimSpace(channel))
	if channel != "whatsapp" && channel != "whatsapp_cloud" {
		return ""
	}
	raw := strings.TrimSpace(strings.SplitN(externalID, "@", 2)[0])
	if raw == "" {
		return ""
	}
	for _, char := range raw {
		if char < '0' || char > '9' {
			return ""
		}
	}
	phone := utils.NormalizePhoneTo62(raw)
	if len(phone) < 9 || len(phone) > 15 {
		return ""
	}
	return phone
}

func (s *Service) success(ctx context.Context, channel, provider, userID string) {
	s.store(ctx, s.auditEvent(channel, provider, domainaudit.StatusSuccess, userID))
}

func (s *Service) store(ctx context.Context, event domainaudit.AuditEvent) {
	if s.audit != nil {
		_ = s.audit.Store(ctx, event)
	}
}

func (s *Service) fail(ctx context.Context, channel, provider string, err error) error {
	event := s.auditEvent(channel, provider, domainaudit.StatusFailed, "")
	event.ErrorMessage = failureCategory(err)
	s.store(ctx, event)
	return err
}

func (s *Service) auditEvent(channel, provider, status, actorUserID string) domainaudit.AuditEvent {
	channel = strings.TrimSpace(channel)
	return domainaudit.AuditEvent{
		OccurredAt:  s.now().UTC(),
		ActorUserID: actorUserID,
		Channel:     channel,
		Action:      domainaudit.ActionCreate,
		Resource:    "external_account",
		ResourceID:  actorUserID,
		Status:      status,
		Metadata: map[string]any{
			"provider": provider,
			"channel":  channel,
		},
	}
}

func failureCategory(err error) string {
	var validationErr *serviceidentity.ValidationError
	switch {
	case errors.As(err, &validationErr):
		return "validation"
	case errors.Is(err, serviceidentity.ErrUnauthenticated):
		return "unauthenticated"
	case errors.Is(err, domainidentity.ErrIdentityConflict):
		return "conflict"
	case errors.Is(err, domainidentity.ErrIdentityNotFound):
		return "not_linked"
	case errors.Is(err, domainidentity.ErrPhoneAlreadyRegistered):
		return "phone_already_registered"
	default:
		return "internal"
	}
}

var _ interfaceonboarding.ServiceOnboardingInterface = (*Service)(nil)
