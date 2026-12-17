/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package controller

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
)

// fakeHoglakes serves one fake hoglake per namespace, at <URL>/<namespace>/v1/...,
// so specs in different namespaces never see each other's requests or catalogs.
type fakeHoglakes struct {
	*httptest.Server
	mu   sync.Mutex
	byNS map[string]*fakeHoglake
}

// fakeHoglake is one namespace's hoglake.
type fakeHoglake struct {
	mu         sync.Mutex
	infoStatus int
	version    string
	infoCalls  int
	catalogs   map[string]*fakeCatalog
	requests   []fakeRequest
	createFail createFailure
}

type fakeCatalog struct {
	DataPath  string
	Retention *int64
	Floor     bool
}

// fakeRequest is one recorded catalog request. GET /v1/info is counted, not recorded.
type fakeRequest struct {
	Method, Path, Authorization string
	Body                        map[string]any
}

// createFailure is how POST /v1/catalogs fails.
type createFailure int

const (
	createOK createFailure = iota
	createUnavailable
	createOverlap
	createOutcomeUnknown // stores the catalog, then answers 503 commit_outcome_unknown
)

func newFakeHoglakes() *fakeHoglakes {
	f := &fakeHoglakes{byNS: map[string]*fakeHoglake{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// URL is the base URL a reconciler's ServerURL returns for namespace ns.
func (f *fakeHoglakes) URL(ns string) string { return f.Server.URL + "/" + ns }

// For returns namespace ns's fake, creating it on first use.
func (f *fakeHoglakes) For(ns string) *fakeHoglake {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.byNS[ns]
	if !ok {
		h = &fakeHoglake{infoStatus: http.StatusOK, version: "9.9.9", catalogs: map[string]*fakeCatalog{}}
		f.byNS[ns] = h
	}
	return h
}

func (f *fakeHoglakes) serve(w http.ResponseWriter, r *http.Request) {
	ns, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	f.For(ns).serve(w, r, "/"+rest)
}

func (h *fakeHoglake) serve(w http.ResponseWriter, r *http.Request, path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Method == http.MethodGet && path == "/v1/info" {
		h.infoCalls++
		if h.infoStatus != http.StatusOK {
			writeJSON(w, h.infoStatus, errorBody("internal"))
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"version": h.version})
		return
	}

	req := fakeRequest{Method: r.Method, Path: path, Authorization: r.Header.Get("Authorization")}
	if data, _ := io.ReadAll(r.Body); len(data) > 0 {
		_ = json.Unmarshal(data, &req.Body)
	}
	h.requests = append(h.requests, req)
	if r.Method == http.MethodDelete {
		defer GinkgoRecover()
		Fail("the operator sent DELETE " + path)
	}

	parts := strings.Split(strings.TrimPrefix(path, "/v1/catalogs"), "/")
	switch {
	case path == "/v1/catalogs" && r.Method == http.MethodGet:
		list := []map[string]any{}
		for name, c := range h.catalogs {
			list = append(list, catalogJSON(name, c))
		}
		writeJSON(w, http.StatusOK, list)
	case path == "/v1/catalogs" && r.Method == http.MethodPost:
		h.create(w, req.Body)
	case len(parts) == 2 && r.Method == http.MethodGet:
		if c, ok := h.catalogs[parts[1]]; ok {
			writeJSON(w, http.StatusOK, catalogJSON(parts[1], c))
		} else {
			writeJSON(w, http.StatusNotFound, errorBody("not_found"))
		}
	case len(parts) == 3 && parts[2] == "options" && (r.Method == http.MethodGet || r.Method == http.MethodPatch):
		c, ok := h.catalogs[parts[1]]
		if !ok {
			writeJSON(w, http.StatusNotFound, errorBody("not_found"))
			return
		}
		if r.Method == http.MethodPatch {
			if v, ok := req.Body["snapshot_retention_seconds"]; ok {
				c.Retention = nil
				if f, ok := v.(float64); ok {
					c.Retention = new(int64(f))
				}
			}
			if v, ok := req.Body["consumer_floor"].(bool); ok {
				c.Floor = v
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"snapshot_retention_seconds": c.Retention, "consumer_floor": c.Floor, "earliest_snapshot_id": 0,
		})
	default:
		writeJSON(w, http.StatusNotFound, errorBody("not_found"))
	}
}

func (h *fakeHoglake) create(w http.ResponseWriter, body map[string]any) {
	name, _ := body["name"].(string)
	dataPath, _ := body["data_path"].(string)
	switch h.createFail {
	case createUnavailable:
		writeJSON(w, http.StatusServiceUnavailable, errorBody("unavailable"))
		return
	case createOverlap:
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{errorKey: "validation", "detail": "overlap"})
		return
	}
	if _, ok := h.catalogs[name]; ok {
		writeJSON(w, http.StatusConflict, errorBody("already_exists"))
		return
	}
	h.catalogs[name] = &fakeCatalog{DataPath: dataPath}
	if h.createFail == createOutcomeUnknown {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("commit_outcome_unknown"))
		return
	}
	writeJSON(w, http.StatusCreated, catalogJSON(name, h.catalogs[name]))
}

func catalogJSON(name string, c *fakeCatalog) map[string]any {
	return map[string]any{"name": name, "data_path": c.DataPath, "head_snapshot_id": 0, "schema_version": 0}
}

// Seed stores a catalog as if someone had created it earlier.
func (h *fakeHoglake) Seed(name string, c fakeCatalog) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.catalogs[name] = &c
}

// FailCreate makes POST /v1/catalogs fail as f.
func (h *fakeHoglake) FailCreate(f createFailure) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.createFail = f
}

// Requests returns the recorded catalog requests.
func (h *fakeHoglake) Requests() []fakeRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]fakeRequest(nil), h.requests...)
}

// Count counts recorded requests with this method (and path, unless empty).
func (h *fakeHoglake) Count(method, path string) int {
	n := 0
	for _, r := range h.Requests() {
		if r.Method == method && (path == "" || r.Path == path) {
			n++
		}
	}
	return n
}

// SetInfo makes GET /v1/info answer status, with version when status is 200.
func (h *fakeHoglake) SetInfo(status int, version string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.infoStatus, h.version = status, version
}

// InfoCalls counts GET /v1/info requests.
func (h *fakeHoglake) InfoCalls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.infoCalls
}

const errorKey = "error"

// errorBody is hoglake's ApiError with just a code.
func errorBody(code string) map[string]string { return map[string]string{errorKey: code} }

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
