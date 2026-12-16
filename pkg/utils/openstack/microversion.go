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
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gophercloud/gophercloud/v2"
)

// GetSupportedMicroversions returns the minimum and maximum microversion that is supported by the ServiceClient Endpoint.
func GetSupportedMicroversions(client gophercloud.ServiceClient) (string, string, error) {
	type valueResp struct {
		ID         string `json:"id"`
		Status     string `json:"status"`
		Version    string `json:"version"`
		MinVersion string `json:"min_version"`
	}

	type response struct {
		Version valueResp `json:"version"`
	}
	var resp response
	err := getVersionDocument(client, client.Endpoint, &resp)
	if err != nil && isVersionDocumentMissing(err) {
		parent, ok := parentEndpoint(client.Endpoint)
		if !ok {
			return "", "", err
		}
		resp = response{}
		if parentErr := getVersionDocument(client, parent, &resp); parentErr != nil {
			return "", "", fmt.Errorf("getting version document from %q: %w; retrying at %q: %w", client.Endpoint, err, parent, parentErr)
		}
		err = nil
	}
	if err != nil {
		return "", "", err
	}

	return resp.Version.MinVersion, resp.Version.Version, nil
}

func getVersionDocument(client gophercloud.ServiceClient, url string, into any) error {
	_, err := client.Request(context.TODO(), "GET", url, &gophercloud.RequestOpts{
		JSONResponse: into,
		OkCodes:      []int{200, 300},
	})
	return err
}

// isVersionDocumentMissing reports a 404 or a 3xx other than 300, which some clouds return for the project-scoped endpoint.
func isVersionDocumentMissing(err error) bool {
	var actual int
	var val gophercloud.ErrUnexpectedResponseCode
	var ptr *gophercloud.ErrUnexpectedResponseCode
	switch {
	case errors.As(err, &val):
		actual = val.Actual
	case errors.As(err, &ptr) && ptr != nil:
		actual = ptr.Actual
	default:
		return false
	}
	return actual == http.StatusNotFound || (actual >= 300 && actual < 400 && actual != http.StatusMultipleChoices)
}

// parentEndpoint drops the last path segment and keeps a trailing slash.
func parentEndpoint(endpoint string) (string, bool) {
	trimmed := strings.TrimSuffix(endpoint, "/")
	idx := strings.LastIndex(trimmed, "/")
	if idx < 0 {
		return "", false
	}
	parent := trimmed[:idx+1]
	if strings.HasSuffix(parent, "//") {
		return "", false
	}
	return parent, true
}

// MicroversionSupported checks if a microversion falls in the supported interval.
// It returns true if the version is within the interval and false otherwise.
func MicroversionSupported(version string, minVersion string, maxVersion string) (bool, error) {
	// Parse the version X.Y into X and Y integers that are easier to compare.
	vMajor, v, err := parseMicroversion(version)
	if err != nil {
		return false, err
	}
	minMajor, minimum, err := parseMicroversion(minVersion)
	if err != nil {
		return false, err
	}
	maxMajor, maximum, err := parseMicroversion(maxVersion)
	if err != nil {
		return false, err
	}

	// Check that the major version number is supported.
	if (vMajor < minMajor) || (vMajor > maxMajor) {
		return false, err
	}

	// Check that the minor version number is supported
	if (v <= maximum) && (v >= minimum) {
		return true, nil
	}

	return false, nil
}

// parseMicroversion parses the version X.Y into separate integers X and Y.
// For example, "2.53" becomes 2 and 53.
func parseMicroversion(version string) (int, int, error) {
	parts := strings.Split(version, ".")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid microversion format: %q", version)
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, err
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, err
	}
	return major, minor, nil
}
