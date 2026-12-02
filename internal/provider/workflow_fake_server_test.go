package provider

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keeperhub/keeperhub-go"
)

// Values the fake canonicalize check reacts to, so tests can trigger issues and warnings.
const (
	fakeNonCanonicalValue = "=="
	fakeCanonicalValue    = "==="
	fakeDeprecatedValue   = "deprecated-action"
	fakeReplacementValue  = "current-action"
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
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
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
	// beforeWrite, when set, runs once before the next PUT or PATCH is handled.
	beforeWrite func(*fakeWorkflows)
}

// serve handles the workflow routes and reports whether r was one of them.
func (s *fakeWorkflows) serve(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := r.URL.Path
	switch {
	case p == "/api/openapi" && s.withoutOpenAPI:
		return false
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
		live := s.liveByKey(key)
		if live == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "NOT_FOUND"})
			return
		}
		s.writeWorkflow(w, http.StatusOK, live, nil)
	case http.MethodPut:
		s.put(w, r, key)
	case http.MethodDelete:
		live := s.liveByKey(key)
		if live == nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "NOT_FOUND"})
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
	s.runBeforeWrite()
	body, invalid := parsePutBody(r)
	if invalid != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "INVALID_REQUEST", "message": invalid})
		return
	}
	if issues, _ := fakeCanonicalCheck(body.Nodes); len(issues) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error":   "NON_CANONICAL_DEFINITION",
			"message": fmt.Sprintf("The definition is not in canonical form (%d issues).", len(issues)),
			"issues":  issues,
		})
		return
	}

	desired := fakeWorkflow{
		Key: &key, Name: body.Name, Description: body.Description, Enabled: body.Enabled,
		ProjectID: body.ProjectID, TagID: body.TagID, Nodes: body.Nodes, Edges: body.Edges,
	}
	live := s.liveByKey(key)
	if live == nil {
		if r.Header.Get("If-Match") != "" {
			preconditionFailed(w, nil)
			return
		}
		s.nextID++
		desired.ID = fmt.Sprintf("wf_%d", s.nextID)
		desired.CreatedAt = s.tick()
		desired.UpdatedAt = desired.CreatedAt
		s.store(&desired)
		s.writeWorkflow(w, http.StatusCreated, &desired, map[string]any{"changed": true})
		return
	}

	current := s.etag(live)
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == "*" || !ifMatchSatisfied(r.Header.Get("If-Match"), current) {
		preconditionFailed(w, &current)
		return
	}
	if sameFakeWorkflow(live, &desired) {
		s.writeWorkflow(w, http.StatusOK, live, map[string]any{"changed": false})
		return
	}
	desired.ID, desired.CreatedAt, desired.UpdatedAt = live.ID, live.CreatedAt, s.tick()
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
		s.runBeforeWrite()
		wf := s.byID[id]
		if wf == nil || wf.DeletedAt != nil {
			writeJSON(w, http.StatusNotFound, notFound)
			return
		}
		if current := s.etag(wf); !ifMatchSatisfied(r.Header.Get("If-Match"), current) {
			preconditionFailed(w, &current)
			return
		}
		var body map[string]json.RawMessage
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Failed to update workflow"})
			return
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
			wf.Key = key
		}
		if raw, ok := body["name"]; ok {
			_ = json.Unmarshal(raw, &wf.Name)
		}
		wf.UpdatedAt = s.tick()
		s.writeWorkflow(w, http.StatusOK, wf, nil)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method not allowed"})
	}
}

// serveCanonicalize answers like the route, plus deprecation warnings for fakeDeprecatedValue,
// which the contract allows and the server does not send yet.
func (s *fakeWorkflows) serveCanonicalize(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Nodes json.RawMessage `json:"nodes"`
		Edges json.RawMessage `json:"edges"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || !isJSONArray(body.Nodes) || !isJSONArray(body.Edges) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "INVALID_REQUEST", "message": "`nodes` and `edges` must be arrays of objects.",
		})
		return
	}
	issues, warnings := fakeCanonicalCheck(body.Nodes)
	canonicalNodes := bytes.ReplaceAll(body.Nodes, []byte(`"`+fakeNonCanonicalValue+`"`), []byte(`"`+fakeCanonicalValue+`"`))
	writeJSON(w, http.StatusOK, map[string]any{
		"valid":       len(issues) == 0,
		"canonical":   map[string]any{"nodes": json.RawMessage(canonicalNodes), "edges": body.Edges},
		"contentHash": fakeContentHash(canonicalNodes, body.Edges),
		"issues":      issues,
		"warnings":    warnings,
	})
}

// ifMatchSatisfied is the server's rule: no header passes; otherwise "*" or one listed ETag must match.
func ifMatchSatisfied(header, current string) bool {
	if header == "" {
		return true
	}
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
		"meta": map[string]any{
			"id": wf.ID, "organizationId": "org_test", "etag": etag,
			"contentHash": fakeContentHash(wf.Nodes, wf.Edges), "workflowType": "manual",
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

// fakeCanonicalCheck reports an issue for every fakeNonCanonicalValue string and a
// warning for every fakeDeprecatedValue string in the nodes.
func fakeCanonicalCheck(nodes json.RawMessage) ([]keeperhub.DefinitionIssue, []keeperhub.DefinitionWarning) {
	issues := []keeperhub.DefinitionIssue{}
	warnings := []keeperhub.DefinitionWarning{}
	var decoded any
	if json.Unmarshal(nodes, &decoded) != nil {
		return issues, warnings
	}
	walkJSON("nodes", decoded, func(path, value string) {
		switch value {
		case fakeNonCanonicalValue:
			issues = append(issues, keeperhub.DefinitionIssue{
				Path: path, Code: "NON_CANONICAL_VALUE", Message: "The sanitizer rewrites this value; send the canonical form.",
				Expected: json.RawMessage(`"` + fakeCanonicalValue + `"`),
			})
		case fakeDeprecatedValue:
			replacement := fakeReplacementValue
			warnings = append(warnings, keeperhub.DefinitionWarning{
				Path: path, Code: "DEPRECATED_ACTION", Message: "this action is deprecated", ReplacedBy: &replacement,
			})
		}
	})
	return issues, warnings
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

// fakeContentHash hashes what the server's content hash covers: nodes' id, type and data
// without data.status, and edges' id, source, target, handles and data, keys sorted.
func fakeContentHash(nodes, edges json.RawMessage) string {
	pick := func(raw json.RawMessage, keys []string, dropStatus bool) []any {
		var items []map[string]any
		_ = json.Unmarshal(raw, &items)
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
	canonical, _ := json.Marshal(map[string]any{
		"nodes": pick(nodes, []string{"id", "type", "data"}, true),
		"edges": pick(edges, []string{"id", "source", "target", "sourceHandle", "targetHandle", "data"}, false),
	})
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// seed stores a live workflow out of band and returns its id.
func (s *fakeWorkflows) seed(t *testing.T, key, name, definition string) string {
	t.Helper()
	def, err := parseDefinition(definition)
	if err != nil {
		t.Fatalf("seed definition: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	wf := &fakeWorkflow{ID: fmt.Sprintf("wf_%d", s.nextID), Key: &key, Name: name, Nodes: def.Nodes, Edges: def.Edges}
	wf.CreatedAt = s.tick()
	wf.UpdatedAt = wf.CreatedAt
	s.store(wf)
	return wf.ID
}

// mutate changes the live workflow holding key out of band, as an edit in the UI would.
func (s *fakeWorkflows) mutate(t *testing.T, key string, change func(*fakeWorkflow)) {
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

// onNextWrite runs change on the workflow holding key just before the next PUT or PATCH,
// as if someone edited it between Terraform's refresh and its write.
func (s *fakeWorkflows) onNextWrite(t *testing.T, key string, change func(*fakeWorkflow)) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beforeWrite = func(locked *fakeWorkflows) { locked.mutateLocked(t, key, change) }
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
