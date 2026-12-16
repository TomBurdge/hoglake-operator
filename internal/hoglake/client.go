/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

// Package hoglake builds the client the operator calls a hoglake server with.
package hoglake

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/TomBurdge/hoglake-operator/internal/hoglakeapi"
	"github.com/TomBurdge/hoglake-operator/internal/hoglaketoken"
)

// NewClient returns a client for the hoglake server at baseURL (without /v1).
// With a key, every request carries a fresh operator token bound to catalog;
// with a nil key it sends no Authorization header.
func NewClient(baseURL string, httpClient *http.Client, key *hoglaketoken.SigningKey, catalog string,
	now func() time.Time) (*hoglakeapi.ClientWithResponses, error) {
	opts := []hoglakeapi.ClientOption{hoglakeapi.WithHTTPClient(httpClient)}
	if key != nil {
		opts = append(opts, hoglakeapi.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			token, err := key.Sign(hoglaketoken.CatalogOperatorClaims(catalog, now(), uuid.NewString()))
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			return nil
		}))
	}
	return hoglakeapi.NewClientWithResponses(baseURL+"/v1", opts...)
}
