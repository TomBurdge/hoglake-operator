/*
Copyright 2026 TomBurdge.

Licensed under the MIT License. See LICENSE in the project root.
*/

package hoglakeapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestCreateCatalogSendsHoglakeShape(t *testing.T) {
	const catalog = "demo"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/catalogs" {
			t.Errorf("request = %s %s, want POST /v1/catalogs", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		want := map[string]any{
			"name":      catalog,
			"data_path": "s3://hoglake/demo/",
			"author":    "hoglake-operator",
			"message":   "HoglakeCatalog default/demo",
		}
		if !reflect.DeepEqual(body, want) {
			t.Errorf("body = %v, want %v", body, want)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"name":"demo","data_path":"s3://hoglake/demo/","head_snapshot_id":0,"schema_version":0}`))
	}))
	defer ts.Close()

	c, err := NewClientWithResponses(ts.URL + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	author, message := "hoglake-operator", "HoglakeCatalog default/demo"
	resp, err := c.CreateCatalogWithResponse(context.Background(), CreateCatalogJSONRequestBody{
		Name:     catalog,
		DataPath: "s3://hoglake/demo/",
		Author:   &author,
		Message:  &message,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.JSON201 == nil || resp.JSON201.Name != catalog {
		t.Fatalf("JSON201 = %+v (status %d, body %s), want name demo", resp.JSON201, resp.StatusCode(), resp.Body)
	}
}
