package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	domainspace "family-assistant/internal/domain/space"
	mcpHandler "family-assistant/internal/handlers/mcp"
	activityRepo "family-assistant/internal/repositories/activity"
	auditRepo "family-assistant/internal/repositories/audit"
	identityRepo "family-assistant/internal/repositories/identity"
	invitationRepo "family-assistant/internal/repositories/invitation"
	onboardingRepo "family-assistant/internal/repositories/onboarding"
	permissionRepo "family-assistant/internal/repositories/permission"
	reminderRepo "family-assistant/internal/repositories/reminder"
	roleRepo "family-assistant/internal/repositories/role"
	spaceRepo "family-assistant/internal/repositories/space"
	"family-assistant/internal/router"
	activityService "family-assistant/internal/services/activity"
	auditService "family-assistant/internal/services/audit"
	"family-assistant/internal/services/authorization"
	identityService "family-assistant/internal/services/identity"
	invitationService "family-assistant/internal/services/invitation"
	onboardingService "family-assistant/internal/services/onboarding"
	permissionService "family-assistant/internal/services/permission"
	reminderService "family-assistant/internal/services/reminder"
	spaceService "family-assistant/internal/services/space"
	"family-assistant/pkg/config"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestPersonalGroupSpaceArchitecture(t *testing.T) {
	rawDSN, dsnSet := os.LookupEnv("FAMILY_ASSISTANT_TEST_DATABASE_URL")
	dsn := strings.TrimSpace(rawDSN)
	if !dsnSet {
		t.Skip("FAMILY_ASSISTANT_TEST_DATABASE_URL is not set")
	}
	if dsn == "" {
		t.Fatal("FAMILY_ASSISTANT_TEST_DATABASE_URL must not be empty when set")
	}
	assertSafeTestDSN(t, dsn)
	if err := loadIntegrationEnv("../../.env"); err != nil {
		t.Fatalf("worktree .env is required when FAMILY_ASSISTANT_TEST_DATABASE_URL is set: %v", err)
	}
	t.Setenv("CONFIG_PUBLIC_REGISTRATION", "auth.public_registration_enabled")
	t.Setenv("CONFIG_REGISTER_OTP", "auth.register_otp_enabled")
	t.Setenv("MIN_INDEPENDENT_ACCOUNT_AGE", "18")
	t.Setenv("SPACE_INVITATION_TTL_SECONDS", "3600")
	t.Setenv("IDENTITY_LINK_TTL_SECONDS", "600")

	db := resetIntegrationDatabase(t, dsn)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	audits := auditService.NewAuditService(auditRepo.NewAuditRepo(db))
	permissionsRepo := permissionRepo.NewPermissionRepo(db)
	permissions := permissionService.NewPermissionService(permissionsRepo)
	spacesRepo := spaceRepo.NewRepository(db)
	rolesRepo := roleRepo.NewRoleRepo(db)
	accountRegistrar := onboardingService.NewService(onboardingRepo.NewRepository(db), rolesRepo, audits)
	spaces := spaceService.NewService(spacesRepo, rolesRepo, permissionsRepo, audits)
	invitations := invitationService.NewService(invitationRepo.NewRepository(db), spacesRepo, rolesRepo, permissionsRepo, audits, config.InvitationConfig{TTL: time.Hour})
	identities := identityService.NewResolver(identityRepo.NewRepository(db), spacesRepo, permissions)
	links := identityService.NewLinkService(identityRepo.NewRepository(db), audits, config.IdentityConfig{TTL: 10 * time.Minute})
	reminders := reminderService.NewReminderService(
		reminderRepo.NewRepository(db), spacesRepo, authorization.NewAuthorizer(), audits, nil,
	)
	activities := activityService.NewService(
		activityRepo.NewRepository(db), spacesRepo, authorization.NewAuthorizer(), audits,
	)

	routes := router.NewRoutes()
	routes.DB = db
	routes.UserRoutes()
	routes.RoleRoutes()
	routes.PermissionRoutes()
	routes.MenuRoutes()
	routes.AppConfigRoutes()
	routes.AuditRoutes()
	routes.LocationRoutes()
	routes.SpaceRoutes()
	routes.ReminderRoutes(reminders, identities, permissions)
	httpServer := httptest.NewServer(routes.App)
	t.Cleanup(httpServer.Close)

	mcpServer := httptest.NewServer(mcpHandler.NewHTTPHandler(config.MCPConfig{
		ServerKey:     "integration-only-server-key",
		ProfileHeader: "X-Hermes-Profile",
	}, identities, links, accountRegistrar, spaces, reminders, mcpHandler.ToolServices{
		Invitation: invitations,
		Activity:   activities,
	}))
	t.Cleanup(mcpServer.Close)

	newAccountProfile := "hermes-profile-new-account"
	createdAccount := registerExternalAccount(t, mcpServer.URL, "integration-only-server-key", newAccountProfile, "WhatsApp User", "1990-05-20", "created")
	replayedAccount := registerExternalAccount(t, mcpServer.URL, "integration-only-server-key", newAccountProfile, "WhatsApp User", "1990-05-20", "existing")
	if replayedAccount.UserID != createdAccount.UserID || replayedAccount.SpaceID != createdAccount.SpaceID {
		t.Fatalf("account_register replay = %+v, want existing original IDs", replayedAccount)
	}

	secondProfile := "hermes-profile-second-account"
	secondAccount := registerExternalAccount(t, mcpServer.URL, "integration-only-server-key", secondProfile, "Second WhatsApp User", "1989-04-12", "created")
	if secondAccount.UserID == createdAccount.UserID || secondAccount.SpaceID == createdAccount.SpaceID {
		t.Fatalf("second account_register = %+v, want distinct created IDs", secondAccount)
	}

	assertProfileSpaceList(t, mcpServer.URL, "integration-only-server-key", newAccountProfile, createdAccount.SpaceID)

	for _, account := range []onboardingAccount{
		{name: "first", userID: createdAccount.UserID, spaceID: createdAccount.SpaceID, profileID: newAccountProfile, birthDate: "1990-05-20"},
		{name: "second", userID: secondAccount.UserID, spaceID: secondAccount.SpaceID, profileID: secondProfile, birthDate: "1989-04-12"},
	} {
		assertOnboardingRow(t, db, account)
	}

	var nullCredentialCount int64
	if err := db.Raw(`SELECT COUNT(*) FROM users WHERE id IN (?, ?) AND email IS NULL AND password IS NULL AND phone IS NULL AND password_changed_at IS NULL`, createdAccount.UserID, secondAccount.UserID).Scan(&nullCredentialCount).Error; err != nil {
		t.Fatal(err)
	}
	if nullCredentialCount != 2 {
		t.Fatalf("external-only users with NULL credentials and password_changed_at = %d, want 2", nullCredentialCount)
	}

	beforeUnderage := accountTableCounts(t, db)

	underageProfile := "hermes-profile-underage"
	underage := callMCPTool(t, mcpServer.URL, underageProfile, "integration-only-server-key", "account_register", map[string]any{
		"name": "Underage WhatsApp User", "birth_date": "2010-09-21", "consent": true,
	})
	if !underage.IsError || mcpText(underage) != "invalid input" {
		t.Fatalf("underage account_register = %+v, want invalid input", underage)
	}

	afterUnderage := accountTableCounts(t, db)
	if afterUnderage != beforeUnderage {
		t.Fatalf("underage account changed account tables: before=%+v after=%+v", beforeUnderage, afterUnderage)
	}

	assertOnboardingAuditPrivacy(t, db, "1990-05-20", "1989-04-12", "2010-09-21", newAccountProfile, secondProfile, underageProfile)

	adult := setupAdultArchitecture(t, httpServer.URL, mcpServer.URL, "integration-only-server-key")
	adultOne := adult.adultOne
	adultTwo := adult.adultTwo
	adultTwoSpaces := adult.adultTwoSpaces
	personalOne := adult.personalOne
	sharedOne := adult.sharedOne
	sharedTwo := adult.sharedTwo
	profile := adult.profile

	assertReminderAndActivityFlow(t, db, httpServer.URL, mcpServer.URL, "integration-only-server-key", adultArchitectureState{
		adultOne: adultOne, adultTwo: adultTwo, adultTwoSpaces: adultTwoSpaces,
		personalOne: personalOne, sharedOne: sharedOne, sharedTwo: sharedTwo, profile: profile,
	})
}

type onboardingAccount struct {
	name      string
	userID    string
	spaceID   string
	profileID string
	birthDate string
}

type registeredAccount struct {
	Status  string `json:"status"`
	UserID  string `json:"user_id"`
	SpaceID string `json:"space_id"`
}

type adultArchitectureState struct {
	adultOne       registeredUser
	adultTwo       registeredUser
	adultTwoSpaces []domainspace.ResolvedMembership
	personalOne    domainspace.ResolvedMembership
	sharedOne      domainspace.Space
	sharedTwo      domainspace.Space
	profile        string
}

type accountTableCount struct {
	Users      int64
	Spaces     int64
	Members    int64
	Identities int64
}

func registerExternalAccount(t *testing.T, serverURL, key, profile, name, birthDate, expectedStatus string) registeredAccount {
	t.Helper()
	result := callMCPTool(t, serverURL, profile, key, "account_register", map[string]any{
		"name": name, "birth_date": birthDate, "consent": true,
	})
	var account registeredAccount
	decodeStructured(t, result.StructuredOutput, &account)
	if result.IsError || account.Status != expectedStatus || account.UserID == "" || account.SpaceID == "" {
		t.Fatalf("account_register = %+v/%+v, want %s", result, account, expectedStatus)
	}
	return account
}

func setupAdultArchitecture(t *testing.T, httpURL, mcpURL, key string) adultArchitectureState {
	t.Helper()
	adultOne := registerAndLogin(t, httpURL, "Adult One", "adult-one@example.test", "081234567890")
	adultTwo := registerAndLogin(t, httpURL, "Adult Two", "adult-two@example.test", "081234567891")

	adultOneSpaces := listSpaces(t, httpURL, adultOne.Token)
	adultTwoSpaces := listSpaces(t, httpURL, adultTwo.Token)
	personalOne := requirePersonalSpace(t, adultOneSpaces)
	personalTwo := requirePersonalSpace(t, adultTwoSpaces)
	if personalOne.UserID != adultOne.UserID || personalTwo.UserID != adultTwo.UserID {
		t.Fatalf("personal ownership mismatch: one=%+v two=%+v", personalOne, personalTwo)
	}

	sharedOne := createSharedSpace(t, httpURL, adultOne.Token, "Shared Room")
	sharedTwo := createSharedSpace(t, httpURL, adultOne.Token, "Shared Room")
	invitation := createInvitation(t, httpURL, adultOne.Token, sharedOne.ID, adultTwo.Email)
	acceptInvitation(t, httpURL, adultTwo.Token, invitation.Token)

	linkCode := issueHermesLinkCode(t, httpURL, adultOne.Token)
	profile := "hermes-profile-adult-one"
	identityLink := callMCPTool(t, mcpURL, profile, key, "identity_link", map[string]any{"code": linkCode})
	if identityLink.IsError {
		t.Fatalf("identity_link failed: %+v", identityLink)
	}
	if repeat := callMCPTool(t, mcpURL, "hermes-profile-repeat", key, "identity_link", map[string]any{"code": linkCode}); !repeat.IsError || mcpText(repeat) != "invalid input" {
		t.Fatalf("repeated identity link = %+v, want safe invalid input", repeat)
	}

	spacesResult := callMCPTool(t, mcpURL, profile, key, "space_list", map[string]any{})
	var linkedSpacesOutput mcpSpaceListOutput
	decodeStructured(t, spacesResult.StructuredOutput, &linkedSpacesOutput)
	if spacesResult.IsError || !hasSpace(linkedSpacesOutput.Spaces, personalOne.SpaceID) || !hasSpace(linkedSpacesOutput.Spaces, sharedOne.ID) || !hasSpace(linkedSpacesOutput.Spaces, sharedTwo.ID) {
		t.Fatalf("space_list = %+v", spacesResult)
	}
	memberResult := callMCPTool(t, mcpURL, profile, key, "space_get_members", map[string]any{"space": sharedOne.ID})
	var memberOutput mcpSpaceMembersOutput
	decodeStructured(t, memberResult.StructuredOutput, &memberOutput)
	if memberResult.IsError || len(memberOutput.Members) != 2 || !hasUserName(memberOutput.Members, "Adult One") || !hasUserName(memberOutput.Members, "Adult Two") {
		t.Fatalf("space_get_members = %+v", memberResult)
	}
	assertMembersOmitPrivateFields(t, memberResult)

	return adultArchitectureState{
		adultOne: adultOne, adultTwo: adultTwo, adultTwoSpaces: adultTwoSpaces,
		personalOne: personalOne, sharedOne: sharedOne, sharedTwo: sharedTwo, profile: profile,
	}
}

func assertReminderAndActivityFlow(t *testing.T, db *gorm.DB, httpURL, mcpURL, key string, adult adultArchitectureState) {
	t.Helper()
	sharedReminder := assertReminderFlow(t, mcpURL, key, adult)
	assertActivityFlow(t, mcpURL, key, adult)
	assertForbiddenAndHiddenRequests(t, httpURL, mcpURL, key, adult)
	assertReminderAudit(t, db, adult, sharedReminder)
	assertReminderPersistedAndIsolation(t, db, httpURL, adult, sharedReminder)
}

func assertReminderFlow(t *testing.T, mcpURL, key string, adult adultArchitectureState) mcpReminderOutput {
	t.Helper()
	personalReminder := decodeReminder(t, callMCPTool(t, mcpURL, adult.profile, key, "reminder_create", map[string]any{
		"title": "Personal note", "scheduled_at": "2026-09-21T08:00:00Z",
	}))
	personalList := callMCPTool(t, mcpURL, adult.profile, key, "reminder_list", map[string]any{"from": "2026-09-01T00:00:00Z"})
	var personalReminderOutput mcpReminderListOutput
	decodeStructured(t, personalList.StructuredOutput, &personalReminderOutput)
	if personalList.IsError || !hasReminder(personalReminderOutput.Reminders, personalReminder.ID) {
		t.Fatalf("personal reminder list = %+v", personalList)
	}
	completedPersonal := decodeReminder(t, callMCPTool(t, mcpURL, adult.profile, key, "reminder_complete", map[string]any{
		"reminder_id": personalReminder.ID,
	}))
	if completedPersonal.Status != "COMPLETED" {
		t.Fatalf("completed personal reminder = %+v", completedPersonal)
	}

	sharedReminder := decodeReminder(t, callMCPTool(t, mcpURL, adult.profile, key, "reminder_create", map[string]any{
		"space": adult.sharedOne.ID, "title": "Shared task", "scheduled_at": "2026-09-22T08:00:00Z",
	}))
	sharedList := callMCPTool(t, mcpURL, adult.profile, key, "reminder_list", map[string]any{"space": adult.sharedOne.ID, "from": "2026-09-01T00:00:00Z"})
	var sharedReminderOutput mcpReminderListOutput
	decodeStructured(t, sharedList.StructuredOutput, &sharedReminderOutput)
	if sharedList.IsError || !hasReminder(sharedReminderOutput.Reminders, sharedReminder.ID) {
		t.Fatalf("shared reminder list = %+v", sharedList)
	}
	return sharedReminder
}

func assertActivityFlow(t *testing.T, mcpURL, key string, adult adultArchitectureState) {
	t.Helper()
	activityCreated := callMCPTool(t, mcpURL, adult.profile, key, "activity_create", map[string]any{
		"space": adult.sharedOne.ID, "kind": "breastfeeding", "note": "10 minutes left side", "occurred_at": "2026-09-22T08:30:00Z",
	})
	var activity struct {
		ID      string `json:"id"`
		SpaceID string `json:"space_id"`
		Kind    string `json:"kind"`
	}
	decodeStructured(t, activityCreated.StructuredOutput, &activity)
	if activityCreated.IsError || activity.ID == "" || activity.SpaceID != adult.sharedOne.ID || activity.Kind != "breastfeeding" {
		t.Fatalf("activity_create = %+v/%+v", activityCreated, activity)
	}
	activityList := callMCPTool(t, mcpURL, adult.profile, key, "activity_list", map[string]any{
		"space": adult.sharedOne.ID, "kind": "breastfeeding",
	})
	var activityListOutput struct {
		Activities []struct {
			ID string `json:"id"`
		} `json:"activities"`
	}
	decodeStructured(t, activityList.StructuredOutput, &activityListOutput)
	if activityList.IsError || !hasActivity(activityListOutput.Activities, activity.ID) {
		t.Fatalf("activity_list = %+v/%+v", activityList, activityListOutput)
	}
}

func assertForbiddenAndHiddenRequests(t *testing.T, httpURL, mcpURL, key string, adult adultArchitectureState) {
	t.Helper()
	if status, _ := requestJSON(t, httpURL, http.MethodPost, "/api/reminders", adult.adultTwo.Token, map[string]any{
		"space_id": adult.sharedOne.ID, "title": "Viewer must not create", "scheduled_at": "2026-09-23T08:00:00Z",
	}); status != http.StatusForbidden {
		t.Fatalf("viewer reminder create status = %d, want %d", status, http.StatusForbidden)
	}
	if ambiguous := callMCPTool(t, mcpURL, adult.profile, key, "reminder_list", map[string]any{"space": "Shared Room"}); !ambiguous.IsError || mcpText(ambiguous) != "invalid input" {
		t.Fatalf("ambiguous Space selection = %+v, want safe invalid input", ambiguous)
	}
	if status, _ := requestJSON(t, httpURL, http.MethodGet, "/api/reminders?space_id="+adult.personalOne.SpaceID, adult.adultTwo.Token, nil); status != http.StatusNotFound {
		t.Fatalf("cross-Space list status = %d, want %d", status, http.StatusNotFound)
	}
}

func assertReminderAudit(t *testing.T, db *gorm.DB, adult adultArchitectureState, sharedReminder mcpReminderOutput) {
	t.Helper()
	var auditRow struct {
		ActorUserID string
		Action      string
		ResourceID  string
		Status      string
		Metadata    string
	}
	if err := db.Raw(`
		SELECT COALESCE(actor_user_id::text, '') AS actor_user_id, action, resource_id, status, metadata
		FROM audit_trails
		WHERE resource = 'reminder' AND resource_id = ?
		ORDER BY created_at DESC
		LIMIT 1`, sharedReminder.ID).Scan(&auditRow).Error; err != nil {
		t.Fatal(err)
	}
	if auditRow.ActorUserID != adult.adultOne.UserID || auditRow.ResourceID != sharedReminder.ID || auditRow.Status != "success" {
		t.Fatalf("trusted audit row = %+v", auditRow)
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(auditRow.Metadata), &metadata); err != nil {
		t.Fatalf("decode audit metadata: %v", err)
	}
	for key, want := range map[string]string{"source": "mcp", "channel": "whatsapp", "agent_profile": adult.profile} {
		if got, _ := metadata[key].(string); got != want {
			t.Errorf("audit metadata[%q] = %v, want %q", key, metadata[key], want)
		}
	}
}

func assertReminderPersistedAndIsolation(t *testing.T, db *gorm.DB, httpURL string, adult adultArchitectureState, sharedReminder mcpReminderOutput) {
	t.Helper()
	var persisted struct {
		SpaceID string
		Status  string
	}
	if err := db.Raw(`SELECT space_id, status FROM reminders WHERE id = ?`, sharedReminder.ID).Scan(&persisted).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.SpaceID != adult.sharedOne.ID || persisted.Status != "PENDING" {
		t.Fatalf("persisted shared reminder = %+v", persisted)
	}
	if len(adult.adultTwoSpaces) != 1 {
		t.Fatalf("Space isolation before invitation = %+v", adult.adultTwoSpaces)
	}
	updatedSpaces := listSpaces(t, httpURL, adult.adultTwo.Token)
	if !hasSpace(updatedSpaces, adult.sharedOne.ID) || hasSpace(updatedSpaces, adult.sharedTwo.ID) {
		t.Fatalf("Space isolation after invitation = %+v", updatedSpaces)
	}
}
func assertProfileSpaceList(t *testing.T, serverURL, key, profile, spaceID string) {
	t.Helper()
	result := callMCPTool(t, serverURL, profile, key, "space_list", map[string]any{})
	var spaces mcpSpaceListOutput
	decodeStructured(t, result.StructuredOutput, &spaces)
	if result.IsError || !hasSpace(spaces.Spaces, spaceID) {
		t.Fatalf("new profile space_list = %+v", result)
	}
}

func assertOnboardingRow(t *testing.T, db *gorm.DB, account onboardingAccount) {
	t.Helper()
	t.Run("persisted "+account.name+" onboarding rows", func(t *testing.T) {
		var user struct {
			LoginProvider         string
			BirthDate             time.Time
			AgeVerificationMethod string
			AgeVerifiedAt         *time.Time
		}
		if err := db.Raw(`SELECT login_provider, birth_date, age_verification_method, age_verified_at FROM users WHERE id = ?`, account.userID).Scan(&user).Error; err != nil {
			t.Fatal(err)
		}
		birthDate, err := time.Parse("2006-01-02", account.birthDate)
		if err != nil {
			t.Fatal(err)
		}
		if user.LoginProvider != "hermes" || !user.BirthDate.Equal(birthDate) || user.AgeVerificationMethod != "self_declared" || user.AgeVerifiedAt == nil {
			t.Fatalf("user row = %+v, want hermes/%s/self_declared/verified", user, account.birthDate)
		}

		var count int64
		if err := db.Raw(`SELECT COUNT(*) FROM spaces WHERE created_by_user_id = ? AND type = 'PERSONAL' AND status = 'ACTIVE' AND deleted_at IS NULL`, account.userID).Scan(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("personal spaces for %s = %d, want 1", account.userID, count)
		}
		if err := db.Raw(`SELECT COUNT(*) FROM space_members sm JOIN roles r ON r.id = sm.role_id WHERE sm.space_id = ? AND sm.user_id = ? AND r.name = 'space_owner' AND sm.status = 'ACTIVE' AND sm.deleted_at IS NULL`, account.spaceID, account.userID).Scan(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("space_owner membership for %s = %d, want 1", account.userID, count)
		}
		if err := db.Raw(`SELECT COUNT(*) FROM external_identities WHERE user_id = ? AND provider = 'hermes' AND external_id = ? AND status = 'ACTIVE' AND deleted_at IS NULL`, account.userID, account.profileID).Scan(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("active Hermes identity for %s = %d", account.profileID, count)
		}
	})
}

func accountTableCounts(t *testing.T, db *gorm.DB) accountTableCount {
	t.Helper()
	var counts accountTableCount
	for _, query := range []struct {
		name string
		out  *int64
	}{
		{name: "users", out: &counts.Users},
		{name: "spaces", out: &counts.Spaces},
		{name: "space_members", out: &counts.Members},
		{name: "external_identities", out: &counts.Identities},
	} {
		if err := db.Raw("SELECT COUNT(*) FROM " + query.name).Scan(query.out).Error; err != nil {
			t.Fatal(err)
		}
	}
	return counts
}

func assertOnboardingAuditPrivacy(t *testing.T, db *gorm.DB, privateValues ...string) {
	t.Helper()
	var audits []struct {
		Metadata     string
		Message      string
		ErrorMessage string
	}
	if err := db.Raw(`SELECT COALESCE(metadata, ''), COALESCE(message, ''), COALESCE(error_message, '') FROM audit_trails WHERE resource = 'external_account'`).Scan(&audits).Error; err != nil {
		t.Fatal(err)
	}
	for _, audit := range audits {
		encoded := audit.Metadata + audit.Message + audit.ErrorMessage
		for _, privateValue := range privateValues {
			if strings.Contains(encoded, privateValue) {
				t.Fatalf("private onboarding value %q leaked in audit %+v", privateValue, audit)
			}
		}
	}
}

func loadIntegrationEnv(path string) error {
	file, err := os.Open(path) // #nosec G304 -- integration reads only the worktree .env path.
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) == "" {
			continue
		}
		value = strings.TrimSpace(value)
		value = strings.Trim(value, "\"'")
		_ = os.Setenv(strings.TrimSpace(key), value)
	}
	return scanner.Err()
}

type registeredUser struct {
	UserID string
	Email  string
	Token  string
}

type apiResponse struct {
	Data    json.RawMessage `json:"data"`
	Error   json.RawMessage `json:"error"`
	Message string          `json:"message"`
}

type invitationResponse struct {
	Token string `json:"token"`
}

type linkCodeResponse struct {
	Code string `json:"code"`
}

type mcpWireResponse struct {
	Result *mcpWireResult `json:"result,omitempty"`
	Error  *mcpWireError  `json:"error,omitempty"`
}

type mcpWireResult struct {
	Content          []mcpWireContent `json:"content"`
	StructuredOutput json.RawMessage  `json:"structuredContent"`
	IsError          bool             `json:"isError"`
}

type mcpWireContent struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type mcpWireError struct {
	Message string `json:"message"`
}

type mcpReminderOutput struct {
	ID        string `json:"id"`
	SpaceID   string `json:"space_id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Scheduled string `json:"scheduled_at"`
}

type mcpSpaceListOutput struct {
	Spaces []domainspace.ResolvedMembership `json:"spaces"`
}

type mcpSpaceMembersOutput struct {
	Members []domainspace.ResolvedMembership `json:"members"`
}

type mcpReminderListOutput struct {
	Reminders []mcpReminderOutput `json:"reminders"`
}

func registerAndLogin(t *testing.T, baseURL, name, email, phone string) registeredUser {
	t.Helper()
	status, response := requestJSON(t, baseURL, http.MethodPost, "/api/user/register", "", map[string]any{
		"name": name, "email": email, "phone": phone, "password": "Strong-pass1!", "birth_date": "1990-01-01",
	})
	if status != http.StatusCreated {
		t.Fatalf("register %s status=%d message=%s error=%s", email, status, response.Message, response.Error)
	}
	var user struct {
		ID string `json:"id"`
	}
	decodeData(t, response.Data, &user)
	if user.ID == "" {
		t.Fatalf("register %s missing user id", email)
	}
	status, response = requestJSON(t, baseURL, http.MethodPost, "/api/user/login", "", map[string]any{
		"identifier": email, "password": "Strong-pass1!",
	})
	if status != http.StatusOK {
		t.Fatalf("login %s status=%d message=%s error=%s", email, status, response.Message, response.Error)
	}
	var auth struct {
		AccessToken string `json:"access_token"`
	}
	decodeData(t, response.Data, &auth)
	if auth.AccessToken == "" {
		t.Fatalf("login %s missing access token", email)
	}
	return registeredUser{UserID: user.ID, Email: email, Token: auth.AccessToken}
}

func listSpaces(t *testing.T, baseURL, token string) []domainspace.ResolvedMembership {
	t.Helper()
	status, response := requestJSON(t, baseURL, http.MethodGet, "/api/spaces", token, nil)
	if status != http.StatusOK {
		t.Fatalf("list Spaces status=%d message=%s error=%s", status, response.Message, response.Error)
	}
	var memberships []domainspace.ResolvedMembership
	decodeData(t, response.Data, &memberships)
	return memberships
}

func requirePersonalSpace(t *testing.T, memberships []domainspace.ResolvedMembership) domainspace.ResolvedMembership {
	t.Helper()
	var personal domainspace.ResolvedMembership
	for _, membership := range memberships {
		if membership.SpaceType == domainspace.TypePersonal {
			if personal.ID != "" {
				t.Fatalf("multiple Personal Spaces: %+v", memberships)
			}
			personal = membership
		}
	}
	if personal.ID == "" {
		t.Fatalf("Personal Space missing: %+v", memberships)
	}
	return personal
}

func createSharedSpace(t *testing.T, baseURL, token, name string) domainspace.Space {
	t.Helper()
	status, response := requestJSON(t, baseURL, http.MethodPost, "/api/spaces", token, map[string]any{
		"name": name, "category": "family",
	})
	if status != http.StatusCreated {
		t.Fatalf("create Shared Space status=%d message=%s error=%s", status, response.Message, response.Error)
	}
	var created domainspace.Space
	decodeData(t, response.Data, &created)
	if created.ID == "" || created.Type != domainspace.TypeShared {
		t.Fatalf("created Shared Space = %+v", created)
	}
	return created
}

func createInvitation(t *testing.T, baseURL, token, spaceID, email string) invitationResponse {
	t.Helper()
	status, response := requestJSON(t, baseURL, http.MethodPost, "/api/spaces/"+spaceID+"/invitations", token, map[string]any{
		"invited_email": email, "role_name": "space_viewer",
	})
	if status != http.StatusCreated {
		t.Fatalf("create invitation status=%d message=%s error=%s", status, response.Message, response.Error)
	}
	var created invitationResponse
	decodeData(t, response.Data, &created)
	if created.Token == "" {
		t.Fatal("invitation token missing")
	}
	return created
}

func acceptInvitation(t *testing.T, baseURL, token, invitation string) {
	t.Helper()
	status, response := requestJSON(t, baseURL, http.MethodPost, "/api/invitations/accept", token, map[string]any{"token": invitation})
	if status != http.StatusOK {
		t.Fatalf("accept invitation status=%d message=%s error=%s", status, response.Message, response.Error)
	}
}

func issueHermesLinkCode(t *testing.T, baseURL, token string) string {
	t.Helper()
	status, response := requestJSON(t, baseURL, http.MethodPost, "/api/hermes/link-codes", token, nil)
	if status != http.StatusCreated {
		t.Fatalf("issue Hermes link code status=%d message=%s error=%s", status, response.Message, response.Error)
	}
	var code linkCodeResponse
	decodeData(t, response.Data, &code)
	if code.Code == "" {
		t.Fatal("Hermes link code missing")
	}
	return code.Code
}

func requestJSON(t *testing.T, baseURL, method, path, token string, payload any) (int, apiResponse) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, baseURL+path, body) // #nosec G704 -- baseURL is a local httptest server.
	if err != nil {
		t.Fatal(err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req) // #nosec G704 -- request targets local httptest server.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var response apiResponse
	if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, response
}

func callMCPTool(t *testing.T, serverURL, profile, key, name string, arguments map[string]any) mcpWireResult {
	t.Helper()
	callMCP(t, serverURL, profile, key, "initialize", map[string]any{
		"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "family-assistant-integration", "version": "1"},
	})
	response := callMCP(t, serverURL, profile, key, "tools/call", map[string]any{
		"name": name, "arguments": arguments,
	})
	if response.Error != nil {
		t.Fatalf("MCP %s protocol error: %s", name, response.Error.Message)
	}
	if response.Result == nil {
		t.Fatalf("MCP %s missing result", name)
	}
	return *response.Result
}

func callMCP(t *testing.T, serverURL, profile, key, method string, params map[string]any) mcpWireResponse {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, serverURL+"/mcp", bytes.NewReader(payload)) // #nosec G704 -- serverURL is a local httptest server.
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Hermes-Profile", profile)
	req.Header.Set("X-Hermes-Channel", "whatsapp")
	res, err := http.DefaultClient.Do(req) // #nosec G704 -- request targets local httptest server.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("MCP %s status=%d", method, res.StatusCode)
	}
	var response mcpWireResponse
	if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	return response
}

func decodeReminder(t *testing.T, result mcpWireResult) mcpReminderOutput {
	t.Helper()
	if result.IsError || len(result.StructuredOutput) == 0 {
		t.Fatalf("MCP reminder result = %+v", result)
	}
	var reminder mcpReminderOutput
	decodeStructured(t, result.StructuredOutput, &reminder)
	if reminder.ID == "" {
		t.Fatalf("MCP reminder missing ID: %+v", result)
	}
	return reminder
}

func decodeStructured(t *testing.T, raw json.RawMessage, destination any) {
	t.Helper()
	if err := json.Unmarshal(raw, destination); err != nil {
		t.Fatalf("decode MCP structured output: %v", err)
	}
}

func decodeData(t *testing.T, raw json.RawMessage, destination any) {
	t.Helper()
	if len(raw) == 0 {
		t.Fatal("API response missing data")
	}
	if err := json.Unmarshal(raw, destination); err != nil {
		t.Fatalf("decode API data: %v", err)
	}
}

func mcpText(result mcpWireResult) string {
	for _, content := range result.Content {
		if content.Type == "text" {
			return content.Text
		}
	}
	return ""
}

func hasSpace(memberships []domainspace.ResolvedMembership, id string) bool {
	for _, membership := range memberships {
		if membership.SpaceID == id {
			return true
		}
	}
	return false
}

func hasUserName(memberships []domainspace.ResolvedMembership, name string) bool {
	for _, membership := range memberships {
		if membership.UserName == name {
			return true
		}
	}
	return false
}

// assertMembersOmitPrivateFields checks the raw space_get_members JSON never exposes identifiers or contact data.
func assertMembersOmitPrivateFields(t *testing.T, result mcpWireResult) {
	t.Helper()
	var raw struct {
		Members []map[string]json.RawMessage `json:"members"`
	}
	decodeStructured(t, result.StructuredOutput, &raw)
	if len(raw.Members) == 0 {
		t.Fatalf("space_get_members returned no members: %+v", result)
	}
	for _, member := range raw.Members {
		for _, key := range []string{"user_id", "user_email", "role_id"} {
			if _, found := member[key]; found {
				t.Fatalf("space_get_members member exposes %q: %s", key, result.StructuredOutput)
			}
		}
	}
}

func hasReminder(reminders []mcpReminderOutput, id string) bool {
	for _, reminder := range reminders {
		if reminder.ID == id {
			return true
		}
	}
	return false
}

func hasActivity(activities []struct {
	ID string `json:"id"`
}, id string) bool {
	for _, activity := range activities {
		if activity.ID == id {
			return true
		}
	}
	return false
}

func resetIntegrationDatabase(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{TranslateError: true})
	if err != nil {
		t.Fatalf("open GORM test database: %v", err)
	}
	if err := db.Exec("DROP SCHEMA public CASCADE").Error; err != nil {
		t.Fatalf("reset test schema: %v", err)
	}
	if err := db.Exec("CREATE SCHEMA public").Error; err != nil {
		t.Fatalf("recreate test schema: %v", err)
	}
	migration, err := migrate.New("file://../../migrations", dsn)
	if err != nil {
		t.Fatalf("open migrations: %v", err)
	}
	t.Cleanup(func() { _, _ = migration.Close() })
	if err := migration.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("migration setup: %v", err)
	}
	if err := migration.Down(); err != nil && !errors.Is(err, migrate.ErrNilVersion) && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("migration down: %v", err)
	}
	if err := migration.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("migration up: %v", err)
	}
	return db
}

func assertSafeTestDSN(t *testing.T, dsn string) {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost" {
		t.Fatalf("non-local host")
	}
	if strings.Trim(parsed.Path, "/") != "family_assistant_test" {
		t.Fatalf("wrong database")
	}
}
