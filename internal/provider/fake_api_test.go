package provider

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/keeperhub/keeperhub-go"
)

// fakeAPI is the state behind the fake server's project, tag, failure alert, action schema and
// integration routes. Its rules follow the KeeperHub API closely enough to exercise the provider.
type fakeAPI struct {
	ids   int
	clock int

	projects map[string]*keeperhub.ProjectDetail
	tags     map[string]*keeperhub.TagDetail
	// alerts holds one entry per existing workflow.
	alerts map[string]*fakeAlerts
	// orgAlerts are the failure alert settings of org_1, the API key's organization.
	orgAlerts fakeOrgAlerts
	// orgAlertsHidden answers the organization's settings with a 404, as when failure alerts
	// are not available to it.
	orgAlertsHidden bool
	// orgPuts records every organization failure alert save, in order.
	orgPuts []keeperhub.OrgFailureAlertsInput
	// userOrganizationID, when set, is the organizationId GET /api/user reports for the API key.
	userOrganizationID *string
	// addressBook holds the organization's entries, newest first.
	addressBook []keeperhub.AddressBookEntry
	// addressPatches records the body of every address book update, in order.
	addressPatches []keeperhub.AddressBookInput
	members        map[string]string
	// unreachable holds the members who cannot receive email.
	unreachable  map[string]bool
	integrations []keeperhub.Integration
	// integrationConfigs holds each integration's stored config, secrets included.
	integrationConfigs map[string]map[string]any
	// integrationWrites records the body of every integration create and update, in order.
	integrationWrites []map[string]any
	actions           map[string]keeperhub.ActionSchema

	// channelChecks counts saved channels that came without the id of an unchanged channel.
	channelChecks int
	// putVersions records the version of every failure alert save, in order.
	putVersions []int

	// intercept, when set, sees each API request first, with the server lock held, and returns
	// true when it has answered it.
	intercept func(api *fakeAPI, w http.ResponseWriter, r *http.Request) bool
}

// fakeAlerts is one workflow's stored failure alert override.
type fakeAlerts struct {
	applies           bool
	version           int
	threshold         *int
	timeLimitMinutes  *int
	recipientUserIDs  []string
	customChannels    bool
	channels          []keeperhub.FailureAlertChannel
	pausedUntil       *string
	pauseUntilSuccess bool
	pauseReason       *string
	disableWorkflow   bool
}

// fakeOrgAlerts is the organization's stored failure alert settings.
type fakeOrgAlerts struct {
	version          int
	threshold        int
	timeLimitMinutes *int
	remindDaily      bool
	notifyRecovery   bool
	// recipientUserIDs is nil while the owners are emailed.
	recipientUserIDs []string
	channels         []keeperhub.FailureAlertChannel
}

// fakeOrgAlertDefaults are the settings of an organization that never saved any.
func fakeOrgAlertDefaults() fakeOrgAlerts {
	six := 360
	return fakeOrgAlerts{threshold: 3, timeLimitMinutes: &six, remindDaily: true, notifyRecovery: true}
}

var fakePalette = []string{"#4A90D9", "#7B61FF", "#E06C75"}

func newFakeAPI() fakeAPI {
	wallet := "0x00000000000000000000000000000000000000A1"
	return fakeAPI{
		projects: map[string]*keeperhub.ProjectDetail{},
		tags:     map[string]*keeperhub.TagDetail{},
		alerts: map[string]*fakeAlerts{
			"wf_scheduled": {applies: true},
			"wf_manual":    {applies: false},
		},
		members:            map[string]string{"user_owner": "owner", "user_admin": "admin", "user_member": "member"},
		integrationConfigs: map[string]map[string]any{},
		orgAlerts:          fakeOrgAlertDefaults(),
		integrations: []keeperhub.Integration{
			{ID: "int_slack", Name: "Team Slack", Type: "slack", IsManaged: true, CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-02T00:00:00Z"},
			{ID: "int_discord", Name: "Alerts", Type: "discord", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z"},
			{ID: "int_shared_1", Name: "Shared", Type: "slack", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z"},
			{ID: "int_shared_2", Name: "Shared", Type: "slack", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z"},
			{ID: "int_wallet", Name: "Alerts", Type: "web3", Address: &wallet, CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z"},
		},
		actions: map[string]keeperhub.ActionSchema{
			"web3/read-contract": {
				ActionType:     "web3/read-contract",
				Label:          "Read Contract",
				Description:    "Calls a view function",
				Category:       "Web3",
				Integration:    "web3",
				RequiredFields: map[string]string{"contractAddress": "string - Contract address"},
				OutputFields:   map[string]string{"result": "unknown - Return value"},
			},
		},
	}
}

func (a *fakeAPI) newID(prefix string) string {
	a.ids++
	return fmt.Sprintf("%s_%d", prefix, a.ids)
}

func (a *fakeAPI) now() string {
	a.clock++
	return fmt.Sprintf("2026-03-01T00:%02d:%02dZ", a.clock/60, a.clock%60)
}

// mutate changes the fake's state out of band, as another client would.
func (f *fakeServer) mutate(change func(api *fakeAPI)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.api)
}

// serveAPI answers the routes fakeAPI knows and reports whether it did.
func (f *fakeServer) serveAPI(w http.ResponseWriter, r *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := &f.api
	if a.intercept != nil && a.intercept(a, w, r) {
		return true
	}

	p := r.URL.Path
	switch {
	case p == "/api/projects" || strings.HasPrefix(p, "/api/projects/"):
		a.serveProjects(w, r, strings.TrimPrefix(strings.TrimPrefix(p, "/api/projects"), "/"))
	case p == "/api/tags" || strings.HasPrefix(p, "/api/tags/"):
		a.serveTags(w, r, strings.TrimPrefix(strings.TrimPrefix(p, "/api/tags"), "/"))
	case p == "/api/address-book" || strings.HasPrefix(p, "/api/address-book/"):
		a.serveAddressBook(w, r, strings.TrimPrefix(strings.TrimPrefix(p, "/api/address-book"), "/"))
	case p == "/api/user" && r.Method == http.MethodGet:
		user := map[string]any{"id": "user_owner", "name": "Ada", "isAnonymous": false}
		if a.userOrganizationID != nil {
			user["organizationId"] = *a.userOrganizationID
		}
		writeJSON(w, http.StatusOK, user)
	case strings.HasPrefix(p, "/api/organizations/") && strings.HasSuffix(p, "/failure-alerts"):
		a.serveOrgAlerts(w, r, strings.TrimSuffix(strings.TrimPrefix(p, "/api/organizations/"), "/failure-alerts"))
	case strings.HasPrefix(p, "/api/workflows/") && strings.HasSuffix(p, "/failure-alerts"):
		a.serveAlerts(w, r, strings.TrimSuffix(strings.TrimPrefix(p, "/api/workflows/"), "/failure-alerts"))
	case strings.HasPrefix(p, "/api/action-schemas/"):
		action, ok := a.actions[strings.TrimPrefix(p, "/api/action-schemas/")]
		if !ok {
			apiErrorReply(w, http.StatusNotFound, "Unknown actionType")
			return true
		}
		writeJSON(w, http.StatusOK, action)
	case p == "/api/integrations" && r.Method == http.MethodGet:
		out := []keeperhub.Integration{}
		for _, i := range a.integrations {
			if t := r.URL.Query().Get("type"); t == "" || i.Type == t {
				out = append(out, i)
			}
		}
		writeJSON(w, http.StatusOK, out)
	case p == "/api/integrations" || strings.HasPrefix(p, "/api/integrations/"):
		a.serveIntegration(w, r, strings.TrimPrefix(strings.TrimPrefix(p, "/api/integrations"), "/"))
	default:
		return false
	}
	return true
}

func (a *fakeAPI) serveProjects(w http.ResponseWriter, r *http.Request, id string) {
	if id == "" {
		switch r.Method {
		case http.MethodGet:
			out := make([]keeperhub.ProjectDetail, 0, len(a.projects))
			for _, p := range a.projects {
				out = append(out, *p)
			}
			slices.SortFunc(out, func(x, y keeperhub.ProjectDetail) int { return strings.Compare(x.Name, y.Name) })
			writeJSON(w, http.StatusOK, out)
		case http.MethodPost:
			var in keeperhub.ProjectInput
			if !decodeBody(w, r, &in) {
				return
			}
			name := strings.TrimSpace(deref(in.Name))
			if name == "" {
				apiErrorReply(w, http.StatusBadRequest, "Name is required")
				return
			}
			color := deref(in.Color)
			if color == "" {
				color = fakePalette[len(a.projects)%len(fakePalette)]
			}
			now := a.now()
			p := &keeperhub.ProjectDetail{Project: keeperhub.Project{
				ID: a.newID("proj"), Name: name, Description: trimmedOrNil(in.Description), Color: &color,
				OrganizationID: "org_1", UserID: "user_owner", CreatedAt: now, UpdatedAt: now,
			}}
			a.projects[p.ID] = p
			writeJSON(w, http.StatusCreated, p.Project)
		default:
			apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	p, ok := a.projects[id]
	if !ok {
		apiErrorReply(w, http.StatusNotFound, "Project not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, p)
	case http.MethodPatch:
		var in keeperhub.ProjectInput
		if !decodeBody(w, r, &in) {
			return
		}
		if in.Name != nil {
			if strings.TrimSpace(*in.Name) == "" {
				apiErrorReply(w, http.StatusBadRequest, "Name cannot be empty")
				return
			}
			p.Name = strings.TrimSpace(*in.Name)
		}
		if in.Description != nil {
			p.Description = trimmedOrNil(in.Description)
		}
		if in.Color != nil {
			p.Color = trimmedOrNil(in.Color)
		}
		p.UpdatedAt = a.now()
		writeJSON(w, http.StatusOK, p.Project)
	case http.MethodDelete:
		delete(a.projects, id)
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
	default:
		apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *fakeAPI) serveTags(w http.ResponseWriter, r *http.Request, id string) {
	if id == "" {
		switch r.Method {
		case http.MethodGet:
			out := make([]keeperhub.TagDetail, 0, len(a.tags))
			for _, t := range a.tags {
				out = append(out, *t)
			}
			slices.SortFunc(out, func(x, y keeperhub.TagDetail) int { return strings.Compare(x.Name, y.Name) })
			writeJSON(w, http.StatusOK, out)
		case http.MethodPost:
			var in keeperhub.TagInput
			if !decodeBody(w, r, &in) {
				return
			}
			name := strings.TrimSpace(deref(in.Name))
			if name == "" {
				apiErrorReply(w, http.StatusBadRequest, "Name is required")
				return
			}
			color := deref(in.Color)
			if color == "" {
				color = fakePalette[len(a.tags)%len(fakePalette)]
			}
			now := a.now()
			t := &keeperhub.TagDetail{Tag: keeperhub.Tag{
				ID: a.newID("tag"), Name: name, Color: color,
				OrganizationID: "org_1", UserID: "user_owner", CreatedAt: now, UpdatedAt: now,
			}}
			a.tags[t.ID] = t
			writeJSON(w, http.StatusCreated, t.Tag)
		default:
			apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	t, ok := a.tags[id]
	if !ok {
		apiErrorReply(w, http.StatusNotFound, "Tag not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, t)
	case http.MethodPatch:
		var in keeperhub.TagInput
		if !decodeBody(w, r, &in) {
			return
		}
		if in.Name != nil {
			if strings.TrimSpace(*in.Name) == "" {
				apiErrorReply(w, http.StatusBadRequest, "Name cannot be empty")
				return
			}
			t.Name = strings.TrimSpace(*in.Name)
		}
		if in.Color != nil {
			if *in.Color == "" {
				apiErrorReply(w, http.StatusBadRequest, "Color cannot be empty")
				return
			}
			t.Color = *in.Color
		}
		t.UpdatedAt = a.now()
		writeJSON(w, http.StatusOK, t.Tag)
	case http.MethodDelete:
		delete(a.tags, id)
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
	default:
		apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *fakeAPI) serveAlerts(w http.ResponseWriter, r *http.Request, workflowID string) {
	s, ok := a.alerts[workflowID]
	if !ok {
		apiErrorReply(w, http.StatusNotFound, "Workflow not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.view(workflowID))
	case http.MethodPut:
		var in keeperhub.FailureAlertsInput
		if !decodeBody(w, r, &in) {
			return
		}
		if status, msg := a.saveAlerts(s, in); status != 0 {
			apiErrorReply(w, status, msg)
			return
		}
		writeJSON(w, http.StatusOK, s.view(workflowID))
	default:
		apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// saveAlerts applies in to s as the API does, returning a status and message when it refuses.
func (a *fakeAPI) saveAlerts(s *fakeAlerts, in keeperhub.FailureAlertsInput) (int, string) {
	a.putVersions = append(a.putVersions, in.Version)
	if in.Version != s.version {
		return http.StatusConflict, "These settings were changed by someone else. Reload to see the latest, then save again."
	}
	if in.Threshold != nil && (*in.Threshold < 1 || *in.Threshold > 20) {
		return http.StatusBadRequest, "Failed runs in a row must be a whole number from 1 to 20."
	}
	if in.TimeLimitMinutes != nil && !slices.Contains([]int{0, 60, 360, 1440}, *in.TimeLimitMinutes) {
		return http.StatusBadRequest, "Pick a time limit of 1, 6 or 24 hours, or off."
	}

	var recipients []string
	if in.RecipientUserIDs != nil {
		recipients = []string{}
		manager := false
		for _, id := range in.RecipientUserIDs {
			role, member := a.members[id]
			if member {
				recipients = append(recipients, id)
				manager = manager || role == "owner" || role == "admin"
			}
		}
		if len(recipients) == 0 || !manager {
			return http.StatusBadRequest, "Keep at least one owner or admin who can receive email on the list."
		}
	}

	channels := s.channels
	if !in.CustomChannels {
		channels = nil
	} else if in.Channels != nil {
		var status int
		var msg string
		if channels, status, msg = a.saveChannels(s.channels, in.Channels); status != 0 {
			return status, msg
		}
	}

	paused := in.PausedUntil != nil || in.PauseUntilSuccess
	switch {
	case !paused:
		s.pausedUntil, s.pauseUntilSuccess, s.pauseReason = nil, false, nil
	case deref(in.PausedUntil) == deref(s.pausedUntil) && in.PauseUntilSuccess == s.pauseUntilSuccess:
	case len(in.PauseReason) < 3:
		return http.StatusBadRequest, "Say why you are pausing (3 to 200 characters)."
	default:
		reason := in.PauseReason
		s.pausedUntil, s.pauseUntilSuccess, s.pauseReason = in.PausedUntil, in.PauseUntilSuccess, &reason
	}

	s.threshold = in.Threshold
	s.timeLimitMinutes = in.TimeLimitMinutes
	s.recipientUserIDs = recipients
	s.customChannels = in.CustomChannels
	s.channels = channels
	s.disableWorkflow = in.DisableWorkflow
	s.version++
	return 0, ""
}

// fakeSecretKeys are the credential keys of the integration types the fake knows. Every key of
// another type counts as a secret, as on KeeperHub.
var fakeSecretKeys = map[string][]string{
	"slack":     {"apiKey"},
	"discord":   {"webhookUrl"},
	"telegram":  {"botToken"},
	"pagerduty": {"apiToken", "oauthClientSecret"},
}

// isFakeSecret reports whether key holds a credential for integrations of type kind.
func isFakeSecret(kind, key string) bool {
	keys, known := fakeSecretKeys[kind]
	return !known || slices.Contains(keys, key)
}

// integrationWriteBody is what the fake reads from an integration create or update.
type integrationWriteBody struct {
	Name              *string        `json:"name"`
	Type              string         `json:"type"`
	Config            map[string]any `json:"config"`
	ClearedConfigKeys []string       `json:"clearedConfigKeys"`
}

func (a *fakeAPI) serveIntegration(w http.ResponseWriter, r *http.Request, id string) {
	var body integrationWriteBody
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		var raw map[string]any
		if !decodeBody(w, r, &raw) {
			return
		}
		a.integrationWrites = append(a.integrationWrites, raw)
		encoded, _ := json.Marshal(raw)
		_ = json.Unmarshal(encoded, &body)
	}

	if id == "" {
		if r.Method != http.MethodPost {
			apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if body.Type == "" || body.Config == nil {
			apiErrorReply(w, http.StatusBadRequest, "Request body must include both `type` and `config` fields")
			return
		}
		if body.Type == keeperhub.IntegrationTypeWeb3 && slices.ContainsFunc(a.integrations, func(i keeperhub.Integration) bool {
			return i.Type == keeperhub.IntegrationTypeWeb3
		}) {
			apiErrorReply(w, http.StatusConflict, "This organization already has a web3 integration")
			return
		}
		now := a.now()
		created := keeperhub.Integration{ID: a.newID("int"), Name: deref(body.Name), Type: body.Type, CreatedAt: now, UpdatedAt: now}
		a.integrations = append(a.integrations, created)
		a.integrationConfigs[created.ID] = body.Config
		writeJSON(w, http.StatusOK, created)
		return
	}

	index := slices.IndexFunc(a.integrations, func(i keeperhub.Integration) bool { return i.ID == id })
	if index < 0 {
		apiErrorReply(w, http.StatusNotFound, "Integration not found")
		return
	}
	item := &a.integrations[index]
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.integrationDetail(*item))
	case http.MethodPut:
		if body.Name != nil {
			item.Name = *body.Name
		}
		stored := a.integrationConfigs[id]
		if stored == nil {
			stored = map[string]any{}
		}
		for key, value := range body.Config {
			if isFakeSecret(item.Type, key) && (value == nil || value == "") {
				continue
			}
			stored[key] = value
		}
		for _, key := range body.ClearedConfigKeys {
			if v, ok := body.Config[key]; !ok || v == nil || v == "" {
				delete(stored, key)
			}
		}
		a.integrationConfigs[id] = stored
		item.UpdatedAt = a.now()
		writeJSON(w, http.StatusOK, a.integrationDetail(*item))
	case http.MethodDelete:
		a.integrations = slices.Delete(a.integrations, index, index+1)
		delete(a.integrationConfigs, id)
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
	default:
		apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// integrationDetail is i as KeeperHub returns it, without its secret values.
func (a *fakeAPI) integrationDetail(i keeperhub.Integration) keeperhub.IntegrationDetail {
	detail := keeperhub.IntegrationDetail{
		ID: i.ID, Name: i.Name, Type: i.Type, Config: map[string]any{}, StoredSecretKeys: []string{},
		CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt,
	}
	_, known := fakeSecretKeys[i.Type]
	for _, key := range slices.Sorted(maps.Keys(a.integrationConfigs[i.ID])) {
		value := a.integrationConfigs[i.ID][key]
		switch {
		case !isFakeSecret(i.Type, key):
			detail.Config[key] = value
		case known && value != "":
			if _, ok := value.(string); ok {
				detail.StoredSecretKeys = append(detail.StoredSecretKeys, key)
			}
		}
	}
	return detail
}

// saveChannels checks the channels sent against the saved ones as the API does, returning a status
// and message when it refuses them.
func (a *fakeAPI) saveChannels(saved, sent []keeperhub.FailureAlertChannel) ([]keeperhub.FailureAlertChannel, int, string) {
	channels := []keeperhub.FailureAlertChannel{}
	for _, c := range sent {
		kind, name := a.integration(c.IntegrationID)
		if !slices.Contains([]string{"slack", "discord", "telegram", "pagerduty"}, kind) {
			return nil, http.StatusBadRequest, "Pick a connection that is shared with the whole organization."
		}
		dest := strings.TrimSpace(c.Destination)
		if kind == "discord" {
			dest = ""
		}
		if slices.ContainsFunc(channels, func(x keeperhub.FailureAlertChannel) bool {
			return x.IntegrationID == c.IntegrationID && x.Destination == dest
		}) {
			if dest == "" {
				return nil, http.StatusBadRequest, name + " is already in the list."
			}
			return nil, http.StatusBadRequest, name + " is already in the list for " + dest + "."
		}
		id := c.ID
		unchanged := slices.ContainsFunc(saved, func(x keeperhub.FailureAlertChannel) bool {
			return x.ID == id && x.IntegrationID == c.IntegrationID && x.Destination == dest
		})
		if !unchanged {
			a.channelChecks++
			id = a.newID("ch")
		}
		role := "always"
		if c.Role == "backup" {
			role = "backup"
		}
		channels = append(channels, keeperhub.FailureAlertChannel{
			ID: id, Kind: kind, IntegrationID: c.IntegrationID, Destination: dest, Role: role,
		})
	}
	return channels, 0, ""
}

// owners returns the ids of the organization's owners, sorted.
func (a *fakeAPI) owners() []string {
	var ids []string
	for id, role := range a.members {
		if role == "owner" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// fallbackManagers returns whom KeeperHub emails by default, sorted: the owners who can receive
// email, else the admins who can, else the owners.
func (a *fakeAPI) fallbackManagers() []string {
	for _, role := range []string{"owner", "admin"} {
		var ids []string
		for id, r := range a.members {
			if r == role && !a.unreachable[id] {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			slices.Sort(ids)
			return ids
		}
	}
	return a.owners()
}

func (a *fakeAPI) serveOrgAlerts(w http.ResponseWriter, r *http.Request, orgID string) {
	switch {
	case orgID != "org_1":
		apiErrorReply(w, http.StatusForbidden, "Forbidden")
		return
	case a.orgAlertsHidden:
		apiErrorReply(w, http.StatusNotFound, "Not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.orgAlertsView())
	case http.MethodPut:
		var in keeperhub.OrgFailureAlertsInput
		if !decodeBody(w, r, &in) {
			return
		}
		if status, msg := a.saveOrgAlerts(in); status != 0 {
			apiErrorReply(w, status, msg)
			return
		}
		writeJSON(w, http.StatusOK, a.orgAlertsView())
	default:
		apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// saveOrgAlerts applies in as the API does, returning a status and message when it refuses.
func (a *fakeAPI) saveOrgAlerts(in keeperhub.OrgFailureAlertsInput) (int, string) {
	a.orgPuts = append(a.orgPuts, in)
	s := &a.orgAlerts
	if in.Version != s.version {
		return http.StatusConflict, "These settings were changed by someone else. Reload to see the latest, then save again."
	}
	if in.Threshold < 1 || in.Threshold > 20 {
		return http.StatusBadRequest, "Failed runs in a row must be a whole number from 1 to 20."
	}
	timeLimit := in.TimeLimitMinutes
	if timeLimit != nil && *timeLimit == 0 {
		timeLimit = nil
	}
	if timeLimit != nil && !slices.Contains([]int{60, 360, 1440}, *timeLimit) {
		return http.StatusBadRequest, "Pick a time limit of 1, 6 or 24 hours, or off."
	}
	recipients := []string{}
	manager := false
	for _, id := range in.RecipientUserIDs {
		if role, member := a.members[id]; member && !slices.Contains(recipients, id) {
			recipients = append(recipients, id)
			manager = manager || ((role == "owner" || role == "admin") && !a.unreachable[id])
		}
	}
	if len(recipients) == 0 {
		return http.StatusBadRequest, "Choose at least one person to email."
	}
	if !manager {
		return http.StatusBadRequest, "Keep at least one owner or admin who can receive email on the list."
	}
	channels := s.channels
	if in.Channels != nil {
		var status int
		var msg string
		if channels, status, msg = a.saveChannels(s.channels, in.Channels); status != 0 {
			return status, msg
		}
	}

	sorted := slices.Sorted(slices.Values(recipients))
	if slices.Equal(sorted, a.owners()) {
		recipients = nil
	}
	s.threshold, s.timeLimitMinutes, s.recipientUserIDs, s.channels = in.Threshold, timeLimit, recipients, channels
	if in.RemindDaily != nil {
		s.remindDaily = *in.RemindDaily
	}
	if in.NotifyRecovery != nil {
		s.notifyRecovery = *in.NotifyRecovery
	}
	s.version++
	return 0, ""
}

func (a *fakeAPI) orgAlertsView() keeperhub.OrgFailureAlerts {
	s := a.orgAlerts
	recipients := s.recipientUserIDs
	if recipients == nil {
		recipients = a.fallbackManagers()
	}
	members := []keeperhub.FailureAlertMember{}
	for _, id := range slices.Sorted(maps.Keys(a.members)) {
		members = append(members, keeperhub.FailureAlertMember{UserID: id, Role: a.members[id], Reachable: !a.unreachable[id]})
	}
	channels := s.channels
	if channels == nil {
		channels = []keeperhub.FailureAlertChannel{}
	}
	return keeperhub.OrgFailureAlerts{
		IsDefault:            s.version == 0,
		Threshold:            s.threshold,
		TimeLimitMinutes:     s.timeLimitMinutes,
		RemindDaily:          s.remindDaily,
		NotifyRecovery:       s.notifyRecovery,
		RecipientUserIDs:     recipients,
		RecipientsAreDefault: slices.Equal(slices.Sorted(slices.Values(recipients)), a.fallbackManagers()),
		Channels:             channels,
		Members:              members,
		CanManage:            true,
		Version:              s.version,
	}
}

var fakeAddressPattern = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

// checkAddressBookInput applies the API's rules to an entry other than id, returning a status
// and message when it refuses.
func (a *fakeAPI) checkAddressBookInput(id string, in keeperhub.AddressBookInput) (int, string) {
	if in.Label != nil && strings.TrimSpace(*in.Label) == "" {
		return http.StatusBadRequest, "Label and address are required"
	}
	if in.Address == nil {
		return 0, ""
	}
	address := strings.TrimSpace(*in.Address)
	if !fakeAddressPattern.MatchString(address) {
		return http.StatusBadRequest, "Invalid Ethereum address format"
	}
	if slices.ContainsFunc(a.addressBook, func(e keeperhub.AddressBookEntry) bool {
		return e.ID != id && e.Address == strings.ToLower(address)
	}) {
		return http.StatusConflict, "This address is already in your address book."
	}
	return 0, ""
}

func (a *fakeAPI) serveAddressBook(w http.ResponseWriter, r *http.Request, id string) {
	if id == "" {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, append([]keeperhub.AddressBookEntry{}, a.addressBook...))
		case http.MethodPost:
			var in keeperhub.AddressBookInput
			if !decodeBody(w, r, &in) {
				return
			}
			if in.Label == nil || in.Address == nil {
				apiErrorReply(w, http.StatusBadRequest, "Label and address are required")
				return
			}
			if status, msg := a.checkAddressBookInput("", in); status != 0 {
				apiErrorReply(w, status, msg)
				return
			}
			now := a.now()
			entry := keeperhub.AddressBookEntry{
				ID: a.newID("ab"), Label: strings.TrimSpace(*in.Label),
				Address: strings.ToLower(strings.TrimSpace(*in.Address)), CreatedAt: now, UpdatedAt: now,
			}
			a.addressBook = append([]keeperhub.AddressBookEntry{entry}, a.addressBook...)
			writeJSON(w, http.StatusCreated, entry)
		default:
			apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	index := slices.IndexFunc(a.addressBook, func(e keeperhub.AddressBookEntry) bool { return e.ID == id })
	if index < 0 {
		apiErrorReply(w, http.StatusNotFound, "Address book entry not found")
		return
	}
	entry := &a.addressBook[index]
	switch r.Method {
	case http.MethodPatch:
		var in keeperhub.AddressBookInput
		if !decodeBody(w, r, &in) {
			return
		}
		a.addressPatches = append(a.addressPatches, in)
		if status, msg := a.checkAddressBookInput(id, in); status != 0 {
			apiErrorReply(w, status, msg)
			return
		}
		if in.Label != nil {
			entry.Label = strings.TrimSpace(*in.Label)
		}
		if in.Address != nil {
			entry.Address = strings.ToLower(strings.TrimSpace(*in.Address))
		}
		entry.UpdatedAt = a.now()
		writeJSON(w, http.StatusOK, *entry)
	case http.MethodDelete:
		a.addressBook = slices.Delete(a.addressBook, index, index+1)
		writeJSON(w, http.StatusOK, map[string]bool{"success": true})
	default:
		apiErrorReply(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// integration returns the type and name of the integration with the given id.
func (a *fakeAPI) integration(id string) (kind, name string) {
	for _, i := range a.integrations {
		if i.ID == id {
			return i.Type, i.Name
		}
	}
	return "", ""
}

func (s *fakeAlerts) view(workflowID string) keeperhub.FailureAlerts {
	channels := s.channels
	if channels == nil {
		channels = []keeperhub.FailureAlertChannel{}
	}
	return keeperhub.FailureAlerts{
		WorkflowID: workflowID,
		Applies:    s.applies,
		CanManage:  true,
		Version:    s.version,
		Override: keeperhub.FailureAlertOverride{
			Threshold:         s.threshold,
			TimeLimitMinutes:  s.timeLimitMinutes,
			RecipientUserIDs:  s.recipientUserIDs,
			CustomChannels:    s.customChannels,
			Channels:          channels,
			PausedUntil:       s.pausedUntil,
			PauseUntilSuccess: s.pauseUntilSuccess,
			PauseReason:       s.pauseReason,
			DisableWorkflow:   s.disableWorkflow,
		},
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, out any) bool {
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		apiErrorReply(w, http.StatusBadRequest, "Send a JSON object.")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func apiErrorReply(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message, "request_id": "req_fake"})
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func trimmedOrNil(s *string) *string {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	v := strings.TrimSpace(*s)
	return &v
}
