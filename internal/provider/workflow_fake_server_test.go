package provider

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keeperhub/keeperhub-go"
)

// Values the fake canonicalize route reacts to beyond what the server does today: a
// deprecation warning, which the contract allows, and a refusal that names no issue.
const (
	fakeDeprecatedValue  = "deprecated-action"
	fakeReplacementValue = "current-action"
	fakeRefusedValue     = "refused-without-issue"
)

// fakeWorkflow is one stored workflow row.
type fakeWorkflow struct {
	ID          string
	Key         *string
	Name        string
	Description *string
	Enabled     bool
	ProjectID   *string
	TagID       *string
	Nodes       json.RawMessage
	Edges       json.RawMessage
	// WorkflowType becomes "write" on a save that has a write action and otherwise stays as it was.
	WorkflowType string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	DeletedAt    *time.Time

	IsListed   bool
	ListedSlug *string
	// Price is stored as sent, the way a numeric column keeps the digits it was given.
	Price *string
	// InputSchema is stored the way jsonb returns it: compact, with keys reordered.
	InputSchema json.RawMessage
}

// fakeDelete is one DELETE by key the fake accepted.
type fakeDelete struct {
	Key          string
	PurgeHistory string
}

// fakeWorkflows mirrors the server's workflow routes: by key, by id, canonicalize and the
// API description, with the same status codes, error bodies and precondition rules.
type fakeWorkflows struct {
	mu      sync.Mutex
	byID    map[string]*fakeWorkflow
	nextID  int
	clock   time.Time
	deletes []fakeDelete

	// withoutKeys makes the fake an older server without the key routes.
	withoutKeys bool
	// withoutOpenAPI also drops the API description.
	withoutOpenAPI bool
	// hangOpenAPI, when set, makes /api/openapi never answer until it is closed.
	hangOpenAPI chan struct{}
	// openAPIStatus and canonicalizeStatus, when set, make those routes fail with that status.
	openAPIStatus      int
	canonicalizeStatus int
	// getByKeyStatus, when set, makes GET by key fail with that status.
	getByKeyStatus int
	// contendedPuts is how many of the next PUTs by key answer 503 WRITE_CONTENTION.
	contendedPuts int
	// editCanonicalize, when set, edits every canonicalize response before it is sent.
	editCanonicalize func(map[string]any)
	// canonicalizeBodies are the request bodies canonicalize received.
	canonicalizeBodies []map[string]json.RawMessage
	// beforeWrite, when set, runs once before the next PUT, PATCH or DELETE is handled.
	beforeWrite func(*fakeWorkflows)
	// patchBodies are the PATCH bodies the fake received, in order.
	patchBodies []map[string]json.RawMessage
}

// serve handles the workflow routes and reports whether r was one of them.
func (s *fakeWorkflows) serve(w http.ResponseWriter, r *http.Request) bool {
	if stop := s.openAPIHang(); stop != nil && r.URL.Path == "/api/openapi" {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
		return true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	p := r.URL.Path
	switch {
	case p == "/api/openapi" && s.withoutOpenAPI:
		return false
	case p == "/api/openapi" && s.openAPIStatus != 0:
		writeJSON(w, s.openAPIStatus, map[string]any{"error": http.StatusText(s.openAPIStatus)})
	case p == "/api/openapi" && r.Method == http.MethodGet:
		paths := map[string]any{"/api/workflows": map[string]any{}, "/api/workflows/{id}": map[string]any{}}
		if !s.withoutKeys {
			paths[workflowKeysRoute] = map[string]any{}
			paths["/api/workflows/canonicalize"] = map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"openapi": "3.1.0", "paths": paths})
	case s.withoutKeys:
		return false
	case strings.HasPrefix(p, "/api/workflows/by-key/"):
		s.serveByKey(w, r, strings.TrimPrefix(p, "/api/workflows/by-key/"))
	case p == "/api/workflows/canonicalize" && r.Method == http.MethodPost:
		s.serveCanonicalize(w, r)
	case strings.HasPrefix(p, "/api/workflows/") && !strings.Contains(strings.TrimPrefix(p, "/api/workflows/"), "/"):
		s.serveByID(w, r, strings.TrimPrefix(p, "/api/workflows/"))
	default:
		return false
	}
	return true
}

func (s *fakeWorkflows) serveByKey(w http.ResponseWriter, r *http.Request, key string) {
	if keeperhub.ValidateWorkflowKey(key) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "INVALID_KEY", "message": "key is not a valid workflow key."})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if s.getByKeyStatus != 0 {
			writeEnvelope(w, s.getByKeyStatus, "internal_error", "The workflow could not be read.")
			return
		}
		live := s.liveByKey(key)
		if live == nil {
			writeEnvelope(w, http.StatusNotFound, "not_found", "No live workflow holds this key.")
			return
		}
		s.writeWorkflow(w, http.StatusOK, live, nil)
	case http.MethodPut:
		s.put(w, r, key)
	case http.MethodDelete:
		s.runBeforeWrite()
		live := s.liveByKey(key)
		if live == nil {
			writeEnvelope(w, http.StatusNotFound, "not_found", "No live workflow holds this key.")
			return
		}
		s.deletes = append(s.deletes, fakeDelete{Key: key, PurgeHistory: r.URL.Query().Get("purgeHistory")})
		// Purging history removes runs; the workflow row itself is soft-deleted either way.
		now := s.tick()
		live.DeletedAt = &now
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method not allowed"})
	}
}

// putBody is a PUT by key body after the server's validation.
type putBody struct {
	Name        string
	Description *string
	Enabled     bool
	ProjectID   *string
	TagID       *string
	Nodes       json.RawMessage
	Edges       json.RawMessage
}

// parsePutBody validates a PUT body the way the route does, returning the 400 message on failure.
func parsePutBody(r *http.Request) (putBody, string) {
	var fields map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
		return putBody{}, "The body is not valid JSON."
	}
	if fields == nil {
		return putBody{}, "The body must be a JSON object."
	}
	var body putBody
	if json.Unmarshal(fields["name"], &body.Name) != nil || body.Name == "" {
		return putBody{}, "name is required."
	}
	if !isJSONArray(fields["nodes"]) || !isJSONArray(fields["edges"]) {
		return putBody{}, "nodes and edges must be arrays."
	}
	body.Nodes, body.Edges = fields["nodes"], fields["edges"]
	if raw, ok := fields["enabled"]; ok && json.Unmarshal(raw, &body.Enabled) != nil {
		return putBody{}, "enabled must be a boolean."
	}
	for name, target := range map[string]**string{"description": &body.Description, "projectId": &body.ProjectID, "tagId": &body.TagID} {
		if raw, ok := fields[name]; ok && json.Unmarshal(raw, target) != nil {
			return putBody{}, "description, projectId and tagId must be strings or null."
		}
	}
	return body, ""
}

func (s *fakeWorkflows) put(w http.ResponseWriter, r *http.Request, key string) {
	if s.contendedPuts > 0 {
		s.contendedPuts--
		w.Header().Set("Retry-After", "0")
		writeEnvelope(w, http.StatusServiceUnavailable, "WRITE_CONTENTION",
			"Another write to this workflow is in progress. Try again shortly.")
		return
	}
	s.runBeforeWrite()
	body, invalid := parsePutBody(r)
	if invalid != "" {
		writeEnvelope(w, http.StatusBadRequest, "invalid_input", invalid)
		return
	}
	nodes, edges := fakeSanitize(body.Nodes, body.Edges)
	if issues := fakeStrictIssues(body.Nodes, body.Edges, nodes, edges); len(issues) > 0 {
		writeNonCanonical(w, issues)
		return
	}

	desired := fakeWorkflow{
		Key: &key, Name: body.Name, Description: body.Description, Enabled: body.Enabled,
		ProjectID: body.ProjectID, TagID: body.TagID, Nodes: nodes, Edges: edges,
	}
	ifMatch, hasIfMatch := ifMatchHeader(r)
	live := s.liveByKey(key)
	if live == nil {
		if hasIfMatch {
			preconditionFailed(w, nil)
			return
		}
		s.nextID++
		desired.ID = fmt.Sprintf("wf_%d", s.nextID)
		desired.WorkflowType = fakeWorkflowType(nodes, "read")
		desired.CreatedAt = s.tick()
		desired.UpdatedAt = desired.CreatedAt
		s.store(&desired)
		s.writeWorkflow(w, http.StatusCreated, &desired, map[string]any{"changed": true})
		return
	}

	current := s.etag(live)
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == "*" || (hasIfMatch && !ifMatchSatisfied(ifMatch, current)) {
		preconditionFailed(w, &current)
		return
	}
	if sameFakeWorkflow(live, &desired) {
		s.writeWorkflow(w, http.StatusOK, live, map[string]any{"changed": false})
		return
	}
	desired.ID, desired.CreatedAt, desired.UpdatedAt = live.ID, live.CreatedAt, s.tick()
	desired.WorkflowType = fakeWorkflowType(desired.Nodes, live.WorkflowType)
	// PUT by key leaves the listing alone.
	desired.IsListed, desired.ListedSlug, desired.Price, desired.InputSchema = live.IsListed, live.ListedSlug, live.Price, live.InputSchema
	*live = desired
	s.writeWorkflow(w, http.StatusOK, live, map[string]any{"changed": true})
}

func (s *fakeWorkflows) serveByID(w http.ResponseWriter, r *http.Request, id string) {
	notFound := map[string]any{"error": "Workflow not found"}
	switch r.Method {
	case http.MethodGet:
		// A soft-deleted workflow stays readable for its organization, with meta.deletedAt set.
		wf := s.byID[id]
		if wf == nil {
			writeJSON(w, http.StatusNotFound, notFound)
			return
		}
		s.writeWorkflow(w, http.StatusOK, wf, nil)
	case http.MethodPatch:
		s.patch(w, r, id)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method not allowed"})
	}
}

// patch applies the fields the route applies, with its checks in its order.
func (s *fakeWorkflows) patch(w http.ResponseWriter, r *http.Request, id string) {
	s.runBeforeWrite()
	wf := s.byID[id]
	if wf == nil || wf.DeletedAt != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "Workflow not found"})
		return
	}
	current := s.etag(wf)
	if ifMatch, ok := ifMatchHeader(r); ok && !ifMatchSatisfied(ifMatch, current) {
		preconditionFailed(w, &current)
		return
	}
	var body map[string]json.RawMessage
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Failed to update workflow"})
		return
	}
	s.patchBodies = append(s.patchBodies, body)
	next := *wf
	if isJSONArray(body["nodes"]) || isJSONArray(body["edges"]) {
		sentNodes, sentEdges := orArray(body["nodes"]), orArray(body["edges"])
		nodes, edges := fakeSanitize(sentNodes, sentEdges)
		if r.Header.Get("KeeperHub-Strict") == "1" {
			if issues := fakeStrictIssues(sentNodes, sentEdges, nodes, edges); len(issues) > 0 {
				writeNonCanonical(w, issues)
				return
			}
		}
		if body["nodes"] != nil {
			next.Nodes = nodes
		}
		if body["edges"] != nil {
			next.Edges = edges
		}
	}
	if raw, ok := body["key"]; ok {
		var key *string
		if json.Unmarshal(raw, &key) != nil || (key != nil && keeperhub.ValidateWorkflowKey(*key) != nil) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "INVALID_KEY", "message": "key is not a valid workflow key."})
			return
		}
		if key != nil {
			if holder := s.liveByKey(*key); holder != nil && holder != wf {
				writeJSON(w, http.StatusConflict, map[string]any{
					"error": "KEY_CONFLICT", "message": "Another workflow in this organization already uses this key.",
				})
				return
			}
		}
		next.Key = key
	}
	for name, target := range map[string]any{
		"name": &next.Name, "description": &next.Description, "enabled": &next.Enabled,
		"projectId": &next.ProjectID, "tagId": &next.TagID,
	} {
		if raw, ok := body[name]; ok {
			_ = json.Unmarshal(raw, target)
		}
	}
	if refused := s.patchListing(wf, &next, body); refused != nil {
		writeJSON(w, refused.status, refused.body)
		return
	}
	next.WorkflowType = fakeWorkflowType(next.Nodes, wf.WorkflowType)
	next.UpdatedAt = s.tick()
	*wf = next
	s.writeWorkflow(w, http.StatusOK, wf, nil)
}

type fakeRefusal struct {
	status int
	body   map[string]any
}

// patchListing applies the listing fields of a PATCH with the route's gates: a fixed slug
// while listed, a slug and an input schema to be listed, and one workflow per slug.
func (s *fakeWorkflows) patchListing(wf, next *fakeWorkflow, body map[string]json.RawMessage) *fakeRefusal {
	var sentSlug *string
	_, hasSlug := body["listedSlug"]
	if hasSlug {
		_ = json.Unmarshal(body["listedSlug"], &sentSlug)
		if wf.IsListed && wf.ListedSlug != nil && !equalStringPtr(sentSlug, wf.ListedSlug) {
			return &fakeRefusal{http.StatusBadRequest, map[string]any{
				"error": "This slug cannot be changed after listing. Create a new workflow if you need a different slug.",
			}}
		}
		next.ListedSlug = sentSlug
	}
	var listed *bool
	_ = json.Unmarshal(body["isListed"], &listed)
	unlisting := listed != nil && !*listed && wf.IsListed
	listing := listed != nil && *listed && !wf.IsListed
	if raw, ok := body["inputSchema"]; ok {
		next.InputSchema = fakeJSONB(raw)
	}
	if !unlisting && (listing || wf.IsListed) {
		if next.ListedSlug == nil || strings.TrimSpace(*next.ListedSlug) == "" {
			return &fakeRefusal{http.StatusUnprocessableEntity, map[string]any{
				"error": "SLUG_REQUIRED", "message": "Listed workflows must have a slug.",
			}}
		}
		_, sentSchema := body["inputSchema"]
		if (sentSchema || listing) && len(next.InputSchema) == 0 {
			return &fakeRefusal{http.StatusUnprocessableEntity, map[string]any{
				"error": "INPUT_SCHEMA_REQUIRED", "message": "Listed workflows must declare an `inputSchema`.",
			}}
		}
	}
	if hasSlug && sentSlug != nil {
		for _, other := range s.byID {
			if other != wf && equalStringPtr(other.ListedSlug, sentSlug) {
				return &fakeRefusal{http.StatusBadRequest, map[string]any{
					"error": "This slug is already in use. Choose a different slug.",
				}}
			}
		}
	}
	if raw, ok := body["priceUsdcPerCall"]; ok {
		_ = json.Unmarshal(raw, &next.Price)
	}
	if listed != nil {
		next.IsListed = *listed
	}
	return nil
}

// fakeJSONB stores JSON the way a jsonb column returns it, or nil for null.
func fakeJSONB(raw json.RawMessage) json.RawMessage {
	var v any
	if json.Unmarshal(raw, &v) != nil || v == nil {
		return nil
	}
	out, _ := json.Marshal(v)
	return out
}

func orArray(raw json.RawMessage) json.RawMessage {
	if isJSONArray(raw) {
		return raw
	}
	return json.RawMessage(`[]`)
}

// serveCanonicalize answers like the route, plus a deprecation warning for fakeDeprecatedValue
// and a refusal without issues for fakeRefusedValue.
func (s *fakeWorkflows) serveCanonicalize(w http.ResponseWriter, r *http.Request) {
	switch s.canonicalizeStatus {
	case 0:
	case http.StatusForbidden:
		// The scope check answers in its own shape, not the envelope.
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error":     "insufficient_scope",
			"message":   "This endpoint requires the `mcp:write` scope. This credential is allowed `mcp:read`. Retrying will not widen it.",
			"retryable": false, "required_scope": "mcp:write", "granted_scope": "mcp:read",
		})
		return
	case http.StatusUnauthorized:
		writeEnvelope(w, http.StatusUnauthorized, "unauthorized", "Invalid API key.")
		return
	default:
		writeEnvelope(w, s.canonicalizeStatus, "internal_error", "Failed to canonicalize workflow")
		return
	}
	if r.ContentLength > fakeMaxDefinitionBytes {
		writeEnvelope(w, http.StatusRequestEntityTooLarge, "payload_too_large",
			fmt.Sprintf("Definition too large: %d bytes > %d bytes", r.ContentLength, fakeMaxDefinitionBytes))
		return
	}
	var body map[string]json.RawMessage
	if json.NewDecoder(r.Body).Decode(&body) != nil || body == nil {
		writeEnvelope(w, http.StatusBadRequest, "invalid_input", "The request body is not valid JSON.")
		return
	}
	if !isJSONObjectArray(body["nodes"]) || !isJSONObjectArray(body["edges"]) {
		writeEnvelope(w, http.StatusBadRequest, "invalid_input", "`nodes` and `edges` must be arrays of objects.")
		return
	}
	s.canonicalizeBodies = append(s.canonicalizeBodies, body)
	// Like create, an empty definition is checked as the default trigger and action.
	if isEmptyJSONArray(body["nodes"]) {
		s.nextID++
		nodes, edges := fakeSanitize(fakeDefaultNodes(s.nextID))
		s.sendCanonical(w, map[string]any{
			"valid": true, "canonical": map[string]any{"nodes": nodes, "edges": edges}, "contentHash": nil,
			"issues": []keeperhub.DefinitionIssue{},
			"warnings": []keeperhub.DefinitionWarning{{
				Path: "nodes", Code: "DEFAULT_NODES", Message: "an empty definition is saved with a default trigger and action",
			}},
		})
		return
	}
	nodes, edges := fakeSanitize(body["nodes"], body["edges"])
	issues := fakeStrictIssues(body["nodes"], body["edges"], nodes, edges)
	warnings := []keeperhub.DefinitionWarning{}
	refused := false
	var decoded any
	_ = json.Unmarshal(body["nodes"], &decoded)
	walkJSON("nodes", decoded, func(path, value string) {
		switch value {
		case fakeDeprecatedValue:
			replacement := fakeReplacementValue
			warnings = append(warnings, keeperhub.DefinitionWarning{
				Path: path, Code: "DEPRECATED_ACTION", Message: "this action is deprecated", ReplacedBy: &replacement,
			})
		case fakeRefusedValue:
			refused = true
		}
	})
	s.sendCanonical(w, map[string]any{
		"valid":       len(issues) == 0 && !refused,
		"canonical":   map[string]any{"nodes": nodes, "edges": edges},
		"contentHash": fakeContentHash(nodes, edges),
		"issues":      issues,
		"warnings":    warnings,
	})
}

// fakeMaxDefinitionBytes is the body size above which canonicalize answers 413.
const fakeMaxDefinitionBytes = 1 << 20

func isJSONObjectArray(raw json.RawMessage) bool {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return false
	}
	for _, item := range items {
		trimmed := bytes.TrimSpace(item)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return false
		}
	}
	return true
}

func (s *fakeWorkflows) sendCanonical(w http.ResponseWriter, body map[string]any) {
	if s.editCanonicalize != nil {
		s.editCanonicalize(body)
	}
	writeJSON(w, http.StatusOK, body)
}

// fakeDefaultNodes is a default trigger and action; the server gives them random ids.
func fakeDefaultNodes(n int) (json.RawMessage, json.RawMessage) {
	trigger, action := fmt.Sprintf("default-trigger-%d", n), fmt.Sprintf("default-action-%d", n)
	return json.RawMessage(fmt.Sprintf(`[{"id":%q,"type":"trigger","data":{"label":"","type":"trigger","config":{"triggerType":"Manual"}}},`+
			`{"id":%q,"type":"action","data":{"label":"","type":"action","config":{}}}]`, trigger, action)),
		json.RawMessage(fmt.Sprintf(`[{"id":"default-edge-%d","source":%q,"target":%q}]`, n, trigger, action))
}

func writeNonCanonical(w http.ResponseWriter, issues []keeperhub.DefinitionIssue) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
		"error":   "NON_CANONICAL_DEFINITION",
		"message": fmt.Sprintf("The definition is not in canonical form (%d issues).", len(issues)),
		"issues":  issues,
	})
}

// ifMatchHeader returns the If-Match header and whether it was sent at all; the route treats a
// present but empty header as a precondition no workflow meets.
func ifMatchHeader(r *http.Request) (string, bool) {
	values := r.Header.Values("If-Match")
	return strings.Join(values, ","), len(values) > 0
}

// ifMatchSatisfied is the server's rule: "*" or one listed ETag must match.
func ifMatchSatisfied(header, current string) bool {
	for _, value := range strings.Split(header, ",") {
		if v := strings.TrimSpace(value); v == "*" || v == current {
			return true
		}
	}
	return false
}

func preconditionFailed(w http.ResponseWriter, currentETag *string) {
	writeJSON(w, http.StatusPreconditionFailed, map[string]any{
		"error":       "PRECONDITION_FAILED",
		"message":     "The workflow does not match the precondition in the request.",
		"currentEtag": currentETag,
	})
}

func (s *fakeWorkflows) runBeforeWrite() {
	if hook := s.beforeWrite; hook != nil {
		s.beforeWrite = nil
		hook(s)
	}
}

func (s *fakeWorkflows) store(wf *fakeWorkflow) {
	if s.byID == nil {
		s.byID = map[string]*fakeWorkflow{}
	}
	s.byID[wf.ID] = wf
}

func (s *fakeWorkflows) liveByKey(key string) *fakeWorkflow {
	for _, wf := range s.byID {
		if wf.DeletedAt == nil && wf.Key != nil && *wf.Key == key {
			return wf
		}
	}
	return nil
}

// tick advances the fake's clock so every write gets a new updatedAt and ETag.
func (s *fakeWorkflows) tick() time.Time {
	if s.clock.IsZero() {
		s.clock = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	s.clock = s.clock.Add(time.Second)
	return s.clock
}

// etag is the server's strong ETag: the first 16 hex of the content hash and updatedAt in epoch ms.
func (s *fakeWorkflows) etag(wf *fakeWorkflow) string {
	return fmt.Sprintf(`"%s-%d"`, fakeContentHash(wf.Nodes, wf.Edges)[:16], wf.UpdatedAt.UnixMilli())
}

func (s *fakeWorkflows) writeWorkflow(w http.ResponseWriter, status int, wf *fakeWorkflow, extra map[string]any) {
	var deletedAt *string
	if wf.DeletedAt != nil {
		v := wf.DeletedAt.Format(time.RFC3339Nano)
		deletedAt = &v
	}
	createdAt, updatedAt := wf.CreatedAt.Format(time.RFC3339Nano), wf.UpdatedAt.Format(time.RFC3339Nano)
	etag := s.etag(wf)
	body := map[string]any{
		"id": wf.ID, "key": wf.Key, "name": wf.Name, "description": wf.Description, "enabled": wf.Enabled,
		"projectId": wf.ProjectID, "tagId": wf.TagID, "nodes": wf.Nodes, "edges": wf.Edges,
		"createdAt": createdAt, "updatedAt": updatedAt,
		"isListed": wf.IsListed, "listedSlug": wf.ListedSlug, "priceUsdcPerCall": wf.Price, "inputSchema": wf.InputSchema,
		"meta": map[string]any{
			"id": wf.ID, "organizationId": "org_test", "etag": etag,
			"contentHash": fakeContentHash(wf.Nodes, wf.Edges), "workflowType": wf.WorkflowType,
			"createdAt": createdAt, "updatedAt": updatedAt,
			"deactivatedAt": nil, "deletedAt": deletedAt, "disabledReason": nil,
		},
	}
	for k, v := range extra {
		body[k] = v
	}
	w.Header().Set("ETag", etag)
	writeJSON(w, status, body)
}

// sameFakeWorkflow is the server's no-op test: equal scalars and an equal content hash.
func sameFakeWorkflow(a, b *fakeWorkflow) bool {
	return a.Name == b.Name && a.Enabled == b.Enabled && equalStringPtr(a.Description, b.Description) &&
		equalStringPtr(a.ProjectID, b.ProjectID) && equalStringPtr(a.TagID, b.TagID) &&
		fakeContentHash(a.Nodes, a.Edges) == fakeContentHash(b.Nodes, b.Edges)
}

// walkJSON calls visit with the path of every string in v, visiting object keys in order.
func walkJSON(path string, v any, visit func(path, value string)) {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			walkJSON(path+"."+k, x[k], visit)
		}
	case []any:
		for i, item := range x {
			walkJSON(fmt.Sprintf("%s[%d]", path, i), item, visit)
		}
	case string:
		visit(path, x)
	}
}

var (
	nodeHashKeys = []string{"id", "type", "data"}
	edgeHashKeys = []string{"id", "source", "target", "sourceHandle", "targetHandle", "data"}
)

// fakeHashed keeps what the server's content hash covers: the given keys of each item, and for
// nodes their data without data.status.
func fakeHashed(raw json.RawMessage, keys []string, dropStatus bool) []any {
	var items []map[string]any
	_ = decodeNumbers(raw, &items)
	out := make([]any, 0, len(items))
	for _, item := range items {
		kept := map[string]any{}
		for _, k := range keys {
			if v, ok := item[k]; ok {
				kept[k] = v
			}
		}
		if data, ok := kept["data"].(map[string]any); ok && dropStatus {
			delete(data, "status")
		}
		out = append(out, kept)
	}
	return out
}

// fakeContentHash is the sha256 of the hashed nodes and edges with keys sorted.
func fakeContentHash(nodes, edges json.RawMessage) string {
	canonical, _ := json.Marshal(map[string]any{
		"nodes": fakeHashed(nodes, nodeHashKeys, true),
		"edges": fakeHashed(edges, edgeHashKeys, false),
	})
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// writeEnvelope answers with the app's standard error envelope, which the by-key routes use
// for every error except the ones clients branch on.
func writeEnvelope(w http.ResponseWriter, status int, code, detail string) {
	writeJSON(w, status, map[string]any{"error": code, "detail": detail, "request_id": fmt.Sprintf("req_%d", status)})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// seed stores a live workflow the way the editor creates one, with an empty description,
// and returns its id.
func (s *fakeWorkflows) seed(t *testing.T, key, name, definition string) string {
	t.Helper()
	def, err := parseDefinition(definition)
	if err != nil {
		t.Fatalf("seed definition: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	nodes, edges := fakeSanitize(def.Nodes, def.Edges)
	description := ""
	wf := &fakeWorkflow{
		ID: fmt.Sprintf("wf_%d", s.nextID), Key: &key, Name: name, Description: &description,
		Nodes: nodes, Edges: edges, WorkflowType: fakeWorkflowType(nodes, "read"),
	}
	wf.CreatedAt = s.tick()
	wf.UpdatedAt = wf.CreatedAt
	s.store(wf)
	return wf.ID
}

// mutate changes the live workflow holding testWorkflowKey out of band, as an edit in the UI would.
func (s *fakeWorkflows) mutate(t *testing.T, change func(*fakeWorkflow)) {
	t.Helper()
	s.mutateKey(t, testWorkflowKey, change)
}

// mutateKey changes the live workflow holding key out of band.
func (s *fakeWorkflows) mutateKey(t *testing.T, key string, change func(*fakeWorkflow)) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mutateLocked(t, key, change)
}

func (s *fakeWorkflows) mutateLocked(t *testing.T, key string, change func(*fakeWorkflow)) {
	t.Helper()
	wf := s.liveByKey(key)
	if wf == nil {
		t.Errorf("no live workflow holds key %q", key)
		return
	}
	change(wf)
	wf.UpdatedAt = s.tick()
}

// onNextWrite runs change on the workflow holding testWorkflowKey just before the next PUT,
// PATCH or DELETE, as if someone edited it between Terraform's refresh and its write.
func (s *fakeWorkflows) onNextWrite(t *testing.T, change func(*fakeWorkflow)) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beforeWrite = func(locked *fakeWorkflows) { locked.mutateLocked(t, testWorkflowKey, change) }
}

// live returns a copy of the live workflow holding key, or nil.
func (s *fakeWorkflows) live(key string) *fakeWorkflow {
	s.mu.Lock()
	defer s.mu.Unlock()
	wf := s.liveByKey(key)
	if wf == nil {
		return nil
	}
	c := *wf
	return &c
}

func (s *fakeWorkflows) patches() []map[string]json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.patchBodies)
}

func (s *fakeWorkflows) deleteCalls() []fakeDelete {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.deletes)
}

func (s *fakeWorkflows) setWithoutKeys() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withoutKeys = true
}

func (s *fakeWorkflows) setWithoutOpenAPI() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withoutKeys, s.withoutOpenAPI = true, true
}

// deleteOutside deletes the live workflow holding key out of band: soft-deleted, or with
// removeRow, gone from the store entirely.
func (s *fakeWorkflows) deleteOutside(t *testing.T, key string, removeRow bool) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	wf := s.liveByKey(key)
	if wf == nil {
		t.Errorf("no live workflow holds key %q", key)
		return
	}
	if removeRow {
		delete(s.byID, wf.ID)
		return
	}
	now := s.tick()
	wf.DeletedAt = &now
}

func (s *fakeWorkflows) failOpenAPI(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.openAPIStatus = status
}

func (s *fakeWorkflows) failCanonicalize(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.canonicalizeStatus = status
}

func (s *fakeWorkflows) canonicalizeRequests() []map[string]json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.canonicalizeBodies)
}

// fakeWorkflowType is the server's derivation on a save: "write" once a node has a write
// action, otherwise the current type.
func fakeWorkflowType(nodes json.RawMessage, current string) string {
	var items []struct {
		Data struct {
			Config struct {
				ActionType string `json:"actionType"`
			} `json:"config"`
		} `json:"data"`
	}
	_ = json.Unmarshal(nodes, &items)
	for _, item := range items {
		if t := item.Data.Config.ActionType; strings.Contains(t, "write-contract") || strings.Contains(t, "protocol-write") {
			return "write"
		}
	}
	return current
}

// fakeSanitize is the server's sanitizer for what this fake needs: canonical node and data
// types, a default label, config and status, derived condition group and rule ids with
// normalised operators, positions cut to x and y, and edges cut to their known keys.
func fakeSanitize(nodesRaw, edgesRaw json.RawMessage) (json.RawMessage, json.RawMessage) {
	var nodes, edges []map[string]any
	_ = decodeNumbers(nodesRaw, &nodes)
	_ = decodeNumbers(edgesRaw, &edges)

	outNodes := make([]any, 0, len(nodes))
	for _, raw := range nodes {
		nodeType := "action"
		if raw["type"] == "trigger" {
			nodeType = "trigger"
		}
		rawData, _ := raw["data"].(map[string]any)
		config, _ := rawData["config"].(map[string]any)
		if config == nil {
			config = map[string]any{}
		}
		nodeID, _ := raw["id"].(string)
		data := map[string]any{
			"label":  orDefault(rawData["label"], ""),
			"type":   nodeType,
			"config": fakeNormalizeCondition(config, nodeID),
			"status": orDefault(rawData["status"], "idle"),
		}
		for _, k := range []string{"description", "enabled"} {
			if v, ok := rawData[k]; ok {
				data[k] = v
			}
		}
		position := map[string]any{"x": 0, "y": 0}
		if p, ok := raw["position"].(map[string]any); ok {
			for _, axis := range []string{"x", "y"} {
				if n, ok := p[axis].(json.Number); ok {
					position[axis] = n
				}
			}
		}
		outNodes = append(outNodes, map[string]any{"id": raw["id"], "type": nodeType, "data": data, "position": position})
	}

	outEdges := make([]any, 0, len(edges))
	for _, raw := range edges {
		edge := map[string]any{"id": raw["id"], "source": raw["source"], "target": raw["target"]}
		for _, k := range []string{"type", "sourceHandle", "targetHandle", "label", "data"} {
			if v, ok := raw[k]; ok {
				edge[k] = v
			}
		}
		outEdges = append(outEdges, edge)
	}
	n, _ := json.Marshal(outNodes)
	e, _ := json.Marshal(outEdges)
	return n, e
}

func orDefault(v, fallback any) any {
	if v == nil {
		return fallback
	}
	return v
}

func fakeNormalizeCondition(config map[string]any, nodeID string) map[string]any {
	wrapper, _ := config["conditionConfig"].(map[string]any)
	group, ok := wrapper["group"].(map[string]any)
	if config["actionType"] != "Condition" || !ok {
		return config
	}
	out := maps.Clone(config)
	out["conditionConfig"] = map[string]any{"group": fakeNormalizeGroup(group, nodeID+"-g0")}
	return out
}

func fakeNormalizeGroup(raw map[string]any, path string) map[string]any {
	logic := "AND"
	if l, ok := raw["logic"].(string); ok && strings.ToUpper(strings.TrimSpace(l)) == "OR" {
		logic = "OR"
	}
	items, _ := raw["rules"].([]any)
	rules := make([]any, 0, len(items))
	for i, item := range items {
		rule, _ := item.(map[string]any)
		_, hasRules := rule["rules"]
		_, hasLogic := rule["logic"]
		if hasRules || hasLogic {
			rules = append(rules, fakeNormalizeGroup(rule, fmt.Sprintf("%s-g%d", path, i)))
			continue
		}
		operator := rule["operator"]
		switch operator {
		case "==":
			operator = "==="
		case "!=":
			operator = "!=="
		}
		rules = append(rules, map[string]any{
			"id":           idOr(rule["id"], fmt.Sprintf("%s-r%d", path, i)),
			"leftOperand":  fmt.Sprint(orDefault(rule["leftOperand"], "")),
			"operator":     operator,
			"rightOperand": fmt.Sprint(orDefault(rule["rightOperand"], "")),
		})
	}
	return map[string]any{"id": idOr(raw["id"], path), "logic": logic, "rules": rules}
}

func idOr(v any, derived string) any {
	if id, ok := v.(string); ok && id != "" {
		return id
	}
	return derived
}

func decodeNumbers(raw json.RawMessage, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(out)
}

// fakeStrictIssues is strict mode: every value the sanitizer changed or dropped among the
// values the content hash covers. Values it only adds are not issues.
func fakeStrictIssues(sentNodes, sentEdges, storedNodes, storedEdges json.RawMessage) []keeperhub.DefinitionIssue {
	issues := []keeperhub.DefinitionIssue{}
	var diff func(path string, sent, stored any)
	diff = func(path string, sent, stored any) {
		sm, sIsMap := sent.(map[string]any)
		tm, tIsMap := stored.(map[string]any)
		sl, sIsList := sent.([]any)
		tl, tIsList := stored.([]any)
		switch {
		case sIsMap && tIsMap:
			for _, k := range slices.Sorted(maps.Keys(sm)) {
				if v, ok := tm[k]; ok {
					diff(path+"."+k, sm[k], v)
				} else {
					issues = append(issues, keeperhub.DefinitionIssue{Path: path + "." + k, Code: "NON_CANONICAL_VALUE",
						Message: "The sanitizer drops this key; it is not part of the canonical form."})
				}
			}
		case sIsList && tIsList:
			for i, item := range sl {
				if i >= len(tl) {
					issues = append(issues, keeperhub.DefinitionIssue{Path: fmt.Sprintf("%s[%d]", path, i),
						Code: "NON_CANONICAL_VALUE", Message: "The sanitizer drops this item."})
					continue
				}
				diff(fmt.Sprintf("%s[%d]", path, i), item, tl[i])
			}
		case fmt.Sprint(sent) != fmt.Sprint(stored):
			expected, _ := json.Marshal(stored)
			issues = append(issues, keeperhub.DefinitionIssue{Path: path, Code: "NON_CANONICAL_VALUE",
				Message: "The sanitizer rewrites this value; send the canonical form.", Expected: expected})
		}
	}
	diff("nodes", fakeHashed(sentNodes, nodeHashKeys, true), fakeHashed(storedNodes, nodeHashKeys, true))
	diff("edges", fakeHashed(sentEdges, edgeHashKeys, false), fakeHashed(storedEdges, edgeHashKeys, false))
	return issues
}

// contendPuts makes the next n PUTs by key answer 503 WRITE_CONTENTION with Retry-After: 0.
func (s *fakeWorkflows) contendPuts(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.contendedPuts = n
}

func (s *fakeWorkflows) failGetByKey(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getByKeyStatus = status
}

func (s *fakeWorkflows) setEditCanonicalize(edit func(map[string]any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.editCanonicalize = edit
}

// setHangOpenAPI makes /api/openapi never answer for the rest of the test.
func (s *fakeWorkflows) setHangOpenAPI(t *testing.T) {
	t.Helper()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hangOpenAPI = stop
}

func (s *fakeWorkflows) openAPIHang() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hangOpenAPI
}
