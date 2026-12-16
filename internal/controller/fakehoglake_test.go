/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
}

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
		h = &fakeHoglake{infoStatus: http.StatusOK, version: "9.9.9"}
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
			writeJSON(w, h.infoStatus, map[string]string{"error": "internal"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"version": h.version})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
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

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
