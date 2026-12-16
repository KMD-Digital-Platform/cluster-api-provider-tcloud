/*
Copyright 2023 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package openstack

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
)

type microversionSupported struct {
	Version    string
	MinVersion string
	MaxVersion string
	Supported  bool
	Error      bool
}

func TestMicroversionSupported(t *testing.T) {
	tests := []microversionSupported{
		{
			// Checking min version
			Version:    "2.1",
			MinVersion: "2.1",
			MaxVersion: "2.90",
			Supported:  true,
			Error:      false,
		},
		{
			// Checking max version
			Version:    "2.90",
			MinVersion: "2.1",
			MaxVersion: "2.90",
			Supported:  true,
			Error:      false,
		},
		{
			// Checking too high version
			Version:    "2.95",
			MinVersion: "2.1",
			MaxVersion: "2.90",
			Supported:  false,
			Error:      false,
		},
		{
			// Checking too low version
			Version:    "2.1",
			MinVersion: "2.53",
			MaxVersion: "2.90",
			Supported:  false,
			Error:      false,
		},
		{
			// Invalid version
			Version:    "2.1.53",
			MinVersion: "2.53",
			MaxVersion: "2.90",
			Supported:  false,
			Error:      true,
		},
		{
			// No microversions supported
			Version:    "2.1",
			MinVersion: "",
			MaxVersion: "",
			Supported:  false,
			Error:      true,
		},
	}

	for _, test := range tests {
		supported, err := MicroversionSupported(test.Version, test.MinVersion, test.MaxVersion)
		if test.Error {
			if err == nil {
				t.Error("Expected error but got none!")
			}
		} else {
			if err != nil {
				t.Errorf("Expected no error but got %s", err.Error())
			}
		}
		if test.Supported != supported {
			t.Errorf("Expected supported=%t to be %t, when version=%s, min=%s and max=%s",
				supported, test.Supported, test.Version, test.MinVersion, test.MaxVersion)
		}
	}
}

func TestGetSupportedMicroversions(t *testing.T) {
	const versionDoc = `{"version":{"id":"v2.1","status":"CURRENT","version":"2.60","min_version":"2.1"}}`
	const projectPath = "/v2.1/proj/"
	const parentPath = "/v2.1/"

	type response struct {
		status int
		body   string
	}

	tests := []struct {
		name             string
		responses        map[string]response
		trailingSlash    bool
		wantMin          string
		wantMax          string
		wantErr          bool
		wantRequestCount map[string]int
	}{
		{
			name:             "200 at endpoint does not query parent",
			responses:        map[string]response{projectPath: {200, versionDoc}},
			trailingSlash:    true,
			wantMin:          "2.1",
			wantMax:          "2.60",
			wantRequestCount: map[string]int{projectPath: 1, parentPath: 0},
		},
		{
			name:             "300 at endpoint is accepted",
			responses:        map[string]response{projectPath: {300, versionDoc}},
			trailingSlash:    true,
			wantMin:          "2.1",
			wantMax:          "2.60",
			wantRequestCount: map[string]int{projectPath: 1, parentPath: 0},
		},
		{
			name:             "404 at endpoint falls back to parent",
			responses:        map[string]response{projectPath: {404, "{}"}, parentPath: {200, versionDoc}},
			trailingSlash:    true,
			wantMin:          "2.1",
			wantMax:          "2.60",
			wantRequestCount: map[string]int{projectPath: 1, parentPath: 1},
		},
		{
			name:             "404 at endpoint without trailing slash falls back to parent",
			responses:        map[string]response{projectPath: {404, "{}"}, parentPath: {200, versionDoc}},
			trailingSlash:    false,
			wantMin:          "2.1",
			wantMax:          "2.60",
			wantRequestCount: map[string]int{projectPath: 1, parentPath: 1},
		},
		{
			name:             "404 at both is an error after exactly two requests",
			responses:        map[string]response{projectPath: {404, "{}"}, parentPath: {404, "{}"}},
			trailingSlash:    true,
			wantErr:          true,
			wantRequestCount: map[string]int{projectPath: 1, parentPath: 1},
		},
		{
			name:             "305 at endpoint falls back to parent",
			responses:        map[string]response{projectPath: {305, ""}, parentPath: {200, versionDoc}},
			trailingSlash:    true,
			wantMin:          "2.1",
			wantMax:          "2.60",
			wantRequestCount: map[string]int{projectPath: 1, parentPath: 1},
		},
		{
			name:             "301 without Location falls back to parent",
			responses:        map[string]response{projectPath: {301, ""}, parentPath: {200, versionDoc}},
			trailingSlash:    true,
			wantMin:          "2.1",
			wantMax:          "2.60",
			wantRequestCount: map[string]int{projectPath: 1, parentPath: 1},
		},
		{
			name:             "500 at endpoint is not retried",
			responses:        map[string]response{projectPath: {500, "{}"}, parentPath: {200, versionDoc}},
			trailingSlash:    true,
			wantErr:          true,
			wantRequestCount: map[string]int{projectPath: 1, parentPath: 0},
		},
		{
			name:             "invalid JSON at endpoint is not retried",
			responses:        map[string]response{projectPath: {200, "not json"}, parentPath: {200, versionDoc}},
			trailingSlash:    true,
			wantErr:          true,
			wantRequestCount: map[string]int{projectPath: 1, parentPath: 0},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			counts := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimSuffix(r.URL.Path, "/") + "/"
				mu.Lock()
				counts[path]++
				mu.Unlock()
				resp, ok := tt.responses[path]
				if !ok {
					resp = response{404, "{}"}
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(resp.status)
				fmt.Fprint(w, resp.body)
			}))
			defer server.Close()

			endpoint := server.URL + projectPath
			if !tt.trailingSlash {
				endpoint = strings.TrimSuffix(endpoint, "/")
			}
			client := gophercloud.ServiceClient{
				ProviderClient: &gophercloud.ProviderClient{HTTPClient: *server.Client()},
				Endpoint:       endpoint,
			}

			gotMin, gotMax, err := GetSupportedMicroversions(client)
			if (err != nil) != tt.wantErr {
				t.Fatalf("GetSupportedMicroversions() error = %v, wantErr %v", err, tt.wantErr)
			}
			if gotMin != tt.wantMin || gotMax != tt.wantMax {
				t.Errorf("GetSupportedMicroversions() = (%q, %q), want (%q, %q)", gotMin, gotMax, tt.wantMin, tt.wantMax)
			}
			mu.Lock()
			defer mu.Unlock()
			for path, want := range tt.wantRequestCount {
				if counts[path] != want {
					t.Errorf("requests to %s = %d, want %d", path, counts[path], want)
				}
			}
		})
	}
}
