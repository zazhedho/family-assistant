package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	domainidentity "family-assistant/internal/domain/identity"
	domainpermission "family-assistant/internal/domain/permission"
	domainspace "family-assistant/internal/domain/space"
	"family-assistant/internal/dto"
	serviceauthorization "family-assistant/internal/services/authorization"
	serviceidentity "family-assistant/internal/services/identity"
	"family-assistant/pkg/config"
)

func TestListenPropagatesBindErrorSynchronously(t *testing.T) {
	errAddressInUse := errors.New("address already in use")
	server, bound, err := listenMCP(config.MCPConfig{
		Addr:      "127.0.0.1:8081",
		ServerKey: "secret",
	}, mcpDependencies{}, func(string, string) (net.Listener, error) {
		return nil, errAddressInUse
	})
	if !errors.Is(err, errAddressInUse) {
		t.Fatalf("expected address-in-use bind error, got %v", err)
	}
	if server != nil || bound != nil {
		t.Fatalf("failed bind returned server/listener: server=%v listener=%v", server, bound)
	}
}

func TestMCPConstructorsDoNotExposeLongParameterLists(t *testing.T) {
	functions := map[string]int{
		"NewHTTPHandler": reflect.TypeOf(NewHTTPHandler).NumIn(),
		"NewHTTPServer":  reflect.TypeOf(NewHTTPServer).NumIn(),
		"Listen":         reflect.TypeOf(Listen).NumIn(),
		"listenMCP":      reflect.TypeOf(listenMCP).NumIn(),
	}
	for name, parameterCount := range functions {
		if parameterCount > 7 {
			t.Errorf("%s has %d parameters; expected at most 7", name, parameterCount)
		}
	}
}

func TestHTTPServerUsesSafeTimeoutsWithoutWriteTimeout(t *testing.T) {
	server := NewHTTPServer(config.MCPConfig{Addr: "127.0.0.1:0"}, nil, nil, nil, nil, nil, ToolServices{})
	if server.ReadHeaderTimeout <= 0 {
		t.Fatal("expected MCP ReadHeaderTimeout")
	}
	if server.IdleTimeout <= 0 {
		t.Fatal("expected MCP IdleTimeout")
	}
	if server.WriteTimeout != 0 {
		t.Fatalf("streaming MCP server must not set WriteTimeout, got %s", server.WriteTimeout)
	}
}

func TestHTTPHandlerMountsMCPOnlyAtExactPath(t *testing.T) {
	handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, &resolverStub{
		actor: domainidentity.ActorContext{
			UserID:   "user-1",
			MemberID: "member-1",
			Source:   "mcp",
			RoleName: "parent",
		},
	}, nil, nil, nil, nil, ToolServices{})

	for _, path := range []string{"/", "/other", "/mcp/"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("path %s: expected 404, got %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("MCP path should reach authentication middleware, got %d: %s", rec.Code, rec.Body.String())
	}
}

type mcpServerResponse struct {
	Result *struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		StructuredOutput json.RawMessage `json:"structuredContent"`
		IsError          bool            `json:"isError"`
		Tools            []struct {
			Name         string          `json:"name"`
			Description  string          `json:"description"`
			InputSchema  json.RawMessage `json:"inputSchema"`
			OutputSchema json.RawMessage `json:"outputSchema"`
		} `json:"tools"`
	} `json:"result,omitempty"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func callMCPServer(t *testing.T, serverURL, profile, key, method string, params map[string]any) mcpServerResponse {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	if err != nil {
		t.Fatalf("marshal MCP request: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, serverURL+"/mcp", bytes.NewReader(payload)) // #nosec G704 -- local httptest server.
	if err != nil {
		t.Fatalf("build MCP request: %v", err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Hermes-Profile", profile)
	response, err := http.DefaultClient.Do(req) // #nosec G704 -- local httptest server.
	if err != nil {
		t.Fatalf("MCP request: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read MCP response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("MCP %s status/body = %d/%s", method, response.StatusCode, body)
	}
	var decoded mcpServerResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode MCP %s response %s: %v", method, body, err)
	}
	return decoded
}

func mcpHTTPStatus(t *testing.T, serverURL, profile, key, method string, params map[string]any) int {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	if err != nil {
		t.Fatalf("marshal MCP request: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, serverURL+"/mcp", bytes.NewReader(payload)) // #nosec G704 -- local httptest server.
	if err != nil {
		t.Fatalf("build MCP request: %v", err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Hermes-Profile", profile)
	response, err := http.DefaultClient.Do(req) // #nosec G704 -- local httptest server.
	if err != nil {
		t.Fatalf("MCP request: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	return response.StatusCode
}

func initializeMCPServer(t *testing.T, serverURL string) {
	t.Helper()
	response := callMCPServer(t, serverURL, "new-profile", "secret", "initialize", map[string]any{
		"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "mcp-test", "version": "1"},
	})
	if response.Error != nil {
		t.Fatalf("initialize error: %s", response.Error.Message)
	}
}

func TestHTTPHandlerIdentityLinkNeedsOnlyServerAuthentication(t *testing.T) {
	linkService := &identityLinkServiceStub{identity: &domainidentity.ExternalIdentity{
		ID: "identity-1", UserID: "user-1", Provider: domainidentity.ProviderHermes,
		ExternalID: "new-profile", Status: domainidentity.StatusActive,
	}}
	handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, &resolverStub{err: serviceidentity.ErrUnauthenticated}, linkService, nil, nil, nil, ToolServices{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	initializeMCPServer(t, server.URL)
	response := callMCPServer(t, server.URL, "new-profile", "secret", "tools/call", map[string]any{
		"name": "identity_link", "arguments": map[string]any{"code": "ABC123"},
	})
	if response.Error != nil || response.Result == nil || response.Result.IsError {
		t.Fatalf("identity_link failed: %+v", response)
	}
	if linkService.calls != 1 || linkService.externalID != "new-profile" {
		t.Fatalf("unexpected link call: %+v", linkService)
	}
}

func TestHTTPHandlerProtectedToolRejectsUnlinkedProfile(t *testing.T) {
	resolver := &resolverStub{err: serviceidentity.ErrUnauthenticated}
	handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, resolver, nil, nil, nil, nil, ToolServices{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	initializeMCPServer(t, server.URL)
	response := callMCPServer(t, server.URL, "new-profile", "secret", "tools/call", map[string]any{
		"name": "space_list", "arguments": map[string]any{},
	})
	if response.Error != nil || response.Result == nil || !response.Result.IsError {
		t.Fatalf("space_list should reject unlinked profile: %+v", response)
	}
	if len(response.Result.Content) == 0 || !strings.Contains(response.Result.Content[0].Text, "authentication required") {
		t.Fatalf("space_list leaked or omitted safe auth error: %+v", response.Result.Content)
	}
	if resolver.resolveCall != 1 {
		t.Fatalf("expected one protected resolver call, got %d", resolver.resolveCall)
	}
}

func TestHTTPHandlerExposesOnlyCurrentMCPToolsWhenRemindersAreAbsent(t *testing.T) {
	handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, &resolverStub{}, nil, nil, nil, nil, ToolServices{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	initializeMCPServer(t, server.URL)
	response := callMCPServer(t, server.URL, "new-profile", "secret", "tools/list", map[string]any{})
	if response.Error != nil || response.Result == nil {
		t.Fatalf("tools/list failed: %+v", response)
	}
	got := make([]string, 0, len(response.Result.Tools))
	for _, tool := range response.Result.Tools {
		got = append(got, tool.Name)
	}
	sort.Strings(got)
	want := []string{"account_link", "account_register", "activity_create", "activity_create_with_reminder", "activity_delete", "activity_list", "activity_update", "feeding_leftover_report", "identity_link", "identity_revoke", "invitation_accept", "invitation_create", "invitation_list", "invitation_revoke", "member_remove", "member_update_role", "reminder_complete", "reminder_create", "reminder_delete", "reminder_list", "reminder_update", "space_archive", "space_channel_bind", "space_create", "space_get_members", "space_list", "space_update"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tools = %v, want %v", got, want)
	}
}

func TestHTTPHandlerDescribesActivityToolSelection(t *testing.T) {
	handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, &resolverStub{}, nil, nil, nil, nil, ToolServices{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	initializeMCPServer(t, server.URL)
	response := callMCPServer(t, server.URL, "new-profile", "secret", "tools/list", map[string]any{})
	if response.Error != nil || response.Result == nil {
		t.Fatalf("tools/list failed: %+v", response)
	}
	descriptions := make(map[string]string, len(response.Result.Tools))
	for _, tool := range response.Result.Tools {
		descriptions[tool.Name] = strings.ToLower(tool.Description)
	}
	if !strings.Contains(descriptions["activity_create"], "only an activity") || !strings.Contains(descriptions["activity_create"], "activity_create_with_reminder") {
		t.Errorf("activity_create description does not direct standalone requests: %q", descriptions["activity_create"])
	}
	if !strings.Contains(descriptions["activity_create_with_reminder"], "both are requested") || !strings.Contains(descriptions["activity_create_with_reminder"], "activity_create for activity only") {
		t.Errorf("activity_create_with_reminder description does not direct paired requests: %q", descriptions["activity_create_with_reminder"])
	}
}

func TestHTTPHandlerDescribesFeedingLeftoverReport(t *testing.T) {
	handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, &resolverStub{}, nil, nil, nil, nil, ToolServices{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	initializeMCPServer(t, server.URL)
	response := callMCPServer(t, server.URL, "new-profile", "secret", "tools/list", map[string]any{})
	if response.Error != nil || response.Result == nil {
		t.Fatalf("tools/list failed: %+v", response)
	}
	for _, tool := range response.Result.Tools {
		if tool.Name != "feeding_leftover_report" {
			continue
		}
		description := strings.ToLower(tool.Description)
		for _, want := range []string{"feeding_id", "ask the user", "only way", "feeding_time", "day_summary"} {
			if !strings.Contains(description, want) {
				t.Errorf("description %q lacks %q", tool.Description, want)
			}
		}
		return
	}
	t.Fatal("feeding_leftover_report not listed")
}

func TestHTTPHandlerDescribesActivityReminderSchedulingSchema(t *testing.T) {
	handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, &resolverStub{}, nil, nil, nil, nil, ToolServices{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	initializeMCPServer(t, server.URL)
	response := callMCPServer(t, server.URL, "new-profile", "secret", "tools/list", map[string]any{})
	if response.Error != nil || response.Result == nil {
		t.Fatalf("tools/list failed: %+v", response)
	}
	var inputSchema json.RawMessage
	for _, tool := range response.Result.Tools {
		if tool.Name == "activity_create_with_reminder" {
			inputSchema = tool.InputSchema
			break
		}
	}
	if len(inputSchema) == 0 {
		t.Fatal("activity_create_with_reminder schema not found")
	}
	var schema struct {
		Properties map[string]struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(inputSchema, &schema); err != nil {
		t.Fatalf("decode input schema: %v", err)
	}
	reminderProperties := schema.Properties["reminder"].Properties
	scheduledAt := strings.ToLower(reminderProperties["scheduled_at"].Description)
	afterMinutes := strings.ToLower(reminderProperties["after_minutes"].Description)
	if !strings.Contains(scheduledAt, "rfc3339") || !strings.Contains(scheduledAt, "exactly one of scheduled_at or after_minutes") {
		t.Errorf("scheduled_at schema description = %q", scheduledAt)
	}
	if !strings.Contains(afterMinutes, "positive integer") || !strings.Contains(afterMinutes, "activity.occurred_at") || !strings.Contains(afterMinutes, "exactly one of scheduled_at or after_minutes") {
		t.Errorf("after_minutes schema description = %q", afterMinutes)
	}
}

func TestHTTPHandlerToolOutputSchemasUseHermesObjectRoot(t *testing.T) {
	handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, &resolverStub{}, nil, nil, nil, nil, ToolServices{
		ScheduledMessage: &scheduledMessageServiceStub{},
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	initializeMCPServer(t, server.URL)
	response := callMCPServer(t, server.URL, "profile", "secret", "tools/list", map[string]any{})
	if response.Error != nil || response.Result == nil {
		t.Fatalf("tools/list failed: %+v", response)
	}
	for _, tool := range response.Result.Tools {
		var schema struct {
			Type json.RawMessage `json:"type"`
		}
		if err := json.Unmarshal(tool.OutputSchema, &schema); err != nil {
			t.Fatalf("decode %s output schema: %v", tool.Name, err)
		}
		if string(schema.Type) != `"object"` {
			t.Errorf("%s output schema type = %q, want object: %s", tool.Name, schema.Type, tool.OutputSchema)
		}
	}
}

func TestHTTPHandlerAccountRegisterNeedsServerAuthenticationAndUsesTrustedProfileWhenProvided(t *testing.T) {
	registrar := &registrarStub{result: dto.AccountRegistrationResult{Status: "created", UserID: "user-1", SpaceID: "space-1"}}
	handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, &resolverStub{err: serviceidentity.ErrUnauthenticated}, nil, registrar, nil, nil, ToolServices{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	params := map[string]any{
		"name": "account_register", "arguments": map[string]any{
			"name": "Jane Doe", "birth_date": "1990-05-20", "consent": true,
		},
	}
	if status := mcpHTTPStatus(t, server.URL, "profile-1", "wrong", "tools/call", params); status != http.StatusUnauthorized {
		t.Fatalf("wrong server key status = %d, want %d", status, http.StatusUnauthorized)
	}
	initializeMCPServer(t, server.URL)
	missingProfile := callMCPServer(t, server.URL, "", "secret", "tools/call", params)
	if missingProfile.Error != nil || missingProfile.Result == nil || !missingProfile.Result.IsError ||
		len(missingProfile.Result.Content) == 0 ||
		!strings.Contains(missingProfile.Result.Content[0].Text, "authentication required") {
		t.Fatalf("account_register without profile = %+v, want tool authentication error", missingProfile)
	}
	response := callMCPServer(t, server.URL, "profile-1", "secret", "tools/call", params)
	if response.Error != nil || response.Result == nil || response.Result.IsError {
		t.Fatalf("account_register failed without linked actor: %+v", response)
	}
	if registrar.calls != 1 || registrar.input.Provider != "hermes" || registrar.input.ExternalID != "profile-1" {
		t.Fatalf("registrar input = %+v, calls = %d", registrar.input, registrar.calls)
	}
}

func TestHTTPHandlerUsesSignedIdentityEnvelopeForToolCalls(t *testing.T) {
	registrar := &registrarStub{result: dto.AccountRegistrationResult{Status: "created", UserID: "user-1", SpaceID: "space-1"}}
	handler := NewHTTPHandler(config.MCPConfig{
		ServerKey:      "server-secret",
		IdentitySecret: "identity-secret",
	}, &resolverStub{err: serviceidentity.ErrUnauthenticated}, nil, registrar, nil, nil, ToolServices{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	initialize := callMCPServer(t, server.URL, "stale-profile", "server-secret", "initialize", map[string]any{
		"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "mcp-test", "version": "1"},
	})
	if initialize.Error != nil {
		t.Fatalf("initialize error: %s", initialize.Error.Message)
	}
	tools := callMCPServer(t, server.URL, "stale-profile", "server-secret", "tools/list", map[string]any{})
	if tools.Error != nil || tools.Result == nil {
		t.Fatalf("tools/list error: %+v", tools)
	}
	for _, tool := range tools.Result.Tools {
		if tool.Name == "account_register" && strings.Contains(string(tool.InputSchema), identityArgumentName) {
			t.Fatalf("private identity argument leaked into account_register schema: %s", tool.InputSchema)
		}
	}
	identity := newSignedIdentityEnvelope("identity-secret", time.Now())
	// account_register is DM-only, so sign a private chat instead of the default group.
	identity.ChatID, identity.ChatType = identity.ExternalID, "dm"
	identity.Signature = signIdentityEnvelope("identity-secret", identity)
	response := callMCPServer(t, server.URL, "stale-profile", "server-secret", "tools/call", map[string]any{
		"name": "account_register",
		"arguments": map[string]any{
			"name": "Jane Doe", "birth_date": "1990-05-20", "consent": true,
			identityArgumentName: identity,
		},
	})
	if response.Error != nil || response.Result == nil || response.Result.IsError {
		t.Fatalf("signed identity response = %+v", response)
	}
	if registrar.calls != 1 || registrar.input.ExternalID != identity.ExternalID {
		t.Fatalf("registrar input = %+v, calls = %d", registrar.input, registrar.calls)
	}
}

func TestHTTPHandlerRejectsUnsignedToolCallWhenIdentitySecretConfigured(t *testing.T) {
	registrar := &registrarStub{result: dto.AccountRegistrationResult{Status: "created", UserID: "user-1", SpaceID: "space-1"}}
	handler := NewHTTPHandler(config.MCPConfig{
		ServerKey:      "server-secret",
		IdentitySecret: "identity-secret",
	}, &resolverStub{err: serviceidentity.ErrUnauthenticated}, nil, registrar, nil, nil, ToolServices{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	initialize := callMCPServer(t, server.URL, "profile", "server-secret", "initialize", map[string]any{
		"protocolVersion": "2025-11-25", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "mcp-test", "version": "1"},
	})
	if initialize.Error != nil {
		t.Fatalf("initialize error: %s", initialize.Error.Message)
	}
	response := callMCPServer(t, server.URL, "profile", "server-secret", "tools/call", map[string]any{
		"name":      "account_register",
		"arguments": map[string]any{"name": "Jane Doe", "birth_date": "1990-05-20", "consent": true},
	})
	if response.Error != nil || response.Result == nil || !response.Result.IsError || len(response.Result.Content) == 0 ||
		!strings.Contains(response.Result.Content[0].Text, "authentication required") {
		t.Fatalf("unsigned tool call = %+v, want authentication error", response)
	}
	if registrar.calls != 0 {
		t.Fatalf("unsigned call reached registrar: %+v", registrar)
	}
}

func TestHTTPHandlerProtectedSpaceToolMapsSuccessForbiddenAndNotFound(t *testing.T) {
	spaceID := "00000000-0000-0000-0000-000000000201"
	expectedMember := domainspace.ResolvedMembership{
		ID: "member-1", SpaceID: spaceID, SpaceName: "Jane", SpaceType: domainspace.TypePersonal,
		UserID: "user-1", RoleID: "role-owner", RoleName: "space_owner", Status: domainspace.StatusActive,
	}
	expectedOutput := membershipOutput(expectedMember)
	resolver := &resolverStub{
		actor: domainidentity.ActorContext{UserID: "user-1", Memberships: []domainspace.ResolvedMembership{{
			ID: "00000000-0000-0000-0000-000000000301", SpaceID: spaceID, SpaceName: "Jane", SpaceType: domainspace.TypePersonal,
			UserID: "user-1", RoleID: "role-owner", RoleName: "space_owner", Status: domainspace.StatusActive,
		}}},
		permissions: []domainpermission.Permission{{Resource: "members", Action: "list"}},
	}
	for _, tt := range []struct {
		name    string
		members []domainspace.ResolvedMembership
		err     error
		want    string
	}{
		{name: "success", members: []domainspace.ResolvedMembership{expectedMember}},
		{name: "forbidden", err: serviceauthorization.ErrForbidden, want: "forbidden"},
		{name: "not found", err: serviceauthorization.ErrNotFound, want: "not found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resolver.resolveCall = 0
			service := &mcpSpaceServiceStub{members: tt.members, membersErr: tt.err}
			handler := NewHTTPHandler(config.MCPConfig{ServerKey: "secret"}, resolver, nil, nil, service, nil, ToolServices{})
			server := httptest.NewServer(handler)
			t.Cleanup(server.Close)
			initializeMCPServer(t, server.URL)
			response := callMCPServer(t, server.URL, "profile", "secret", "tools/call", map[string]any{
				"name": "space_get_members", "arguments": map[string]any{"space": spaceID},
			})
			if tt.err == nil {
				assertProtectedSpaceSuccess(t, response, resolver, service, spaceID, expectedOutput)
				return
			}
			if response.Error != nil || response.Result == nil || !response.Result.IsError || len(response.Result.Content) == 0 || !strings.Contains(response.Result.Content[0].Text, tt.want) {
				t.Fatalf("%s response = %+v", tt.name, response)
			}
		})
	}
}

func assertProtectedSpaceSuccess(t *testing.T, response mcpServerResponse, resolver *resolverStub, service *mcpSpaceServiceStub, spaceID string, expectedOutput MembershipOutput) {
	t.Helper()
	if response.Error != nil || response.Result == nil || response.Result.IsError || len(response.Result.StructuredOutput) == 0 {
		t.Fatalf("success response = %+v", response)
	}
	if resolver.resolveCall != 1 || resolver.profileID != "profile" || resolver.channel != "whatsapp" {
		t.Fatalf("resolver identity = calls:%d profile:%q channel:%q, want one trusted profile call", resolver.resolveCall, resolver.profileID, resolver.channel)
	}
	if service.membersCalls != 1 || service.membersUser != "user-1" || service.membersSpace != spaceID {
		t.Fatalf("space service args = calls:%d user:%q space:%q, want one call for trusted user and selected Space", service.membersCalls, service.membersUser, service.membersSpace)
	}
	var payload struct {
		Members []MembershipOutput `json:"members"`
	}
	if err := json.Unmarshal(response.Result.StructuredOutput, &payload); err != nil {
		t.Fatalf("decode success structured output: %v", err)
	}
	if len(payload.Members) != 1 || payload.Members[0] != expectedOutput {
		t.Fatalf("success payload = %+v, want %+v", payload.Members, []MembershipOutput{expectedOutput})
	}
}
