/*
Copyright 2026 The Kubernetes Authors.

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

package clients

import (
	"net/http"
	"testing"

	"github.com/gophercloud/utils/v2/openstack/clientconfig"
	"k8s.io/utils/ptr"
)

func TestElbHTTPClientTLS(t *testing.T) {
	// A public root certificate, used only to check that a PEM parses.
	const goodCA = `-----BEGIN CERTIFICATE-----
MIIBtjCCAVugAwIBAgITBmyf1XSXNmY/Owua2eiedgPySjAKBggqhkjOPQQDAjA5
MQswCQYDVQQGEwJVUzEPMA0GA1UEChMGQW1hem9uMRkwFwYDVQQDExBBbWF6b24g
Um9vdCBDQSAzMB4XDTE1MDUyNjAwMDAwMFoXDTQwMDUyNjAwMDAwMFowOTELMAkG
A1UEBhMCVVMxDzANBgNVBAoTBkFtYXpvbjEZMBcGA1UEAxMQQW1hem9uIFJvb3Qg
Q0EgMzBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABCmXp8ZBf8ANm+gBG1bG8lKl
ui2yEujSLtf6ycXYqm0fc4E7O5hrOXwzpcVOho6AF2hiRVd9RFgdszflZwjrZt6j
QjBAMA8GA1UdEwEB/wQFMAMBAf8wDgYDVR0PAQH/BAQDAgGGMB0GA1UdDgQWBBSr
ttvXBp43rDCGB5Fwx5zEGbF4wDAKBggqhkjOPQQDAgNJADBGAiEA4IWSoxe3jfkr
BqWTrBqYaGFy+uGh0PsceGCmQ5nFuMQCIQCcAu/xlJyzlvnrxir4tiz+OpAUFteM
YyRIHN8wfdVoOw==
-----END CERTIFICATE-----`
	tests := []struct {
		name         string
		verify       *bool
		caCert       []byte
		wantInsecure bool
		wantRootCAs  bool
		wantErr      bool
	}{
		{name: "verify unset verifies with host roots"},
		{name: "verify true verifies", verify: ptr.To(true)},
		{name: "verify false skips verification", verify: ptr.To(false), wantInsecure: true},
		{name: "empty cacert counts as unset", caCert: []byte{}},
		{name: "cacert is the trust root", caCert: []byte(goodCA), wantRootCAs: true},
		{name: "cacert together with verify false", verify: ptr.To(false), caCert: []byte(goodCA), wantInsecure: true, wantRootCAs: true},
		{name: "cacert without a certificate is an error, no fallback to host roots", caCert: []byte("not a pem"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hc, err := elbHTTPClient(clientconfig.Cloud{Verify: tt.verify}, tt.caCert)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			tr, ok := hc.Transport.(*http.Transport)
			if !ok {
				t.Fatalf("transport is %T", hc.Transport)
			}
			cfg := tr.TLSClientConfig
			if cfg.InsecureSkipVerify != tt.wantInsecure {
				t.Errorf("InsecureSkipVerify = %v, want %v", cfg.InsecureSkipVerify, tt.wantInsecure)
			}
			if (cfg.RootCAs != nil) != tt.wantRootCAs {
				t.Errorf("RootCAs set = %v, want %v", cfg.RootCAs != nil, tt.wantRootCAs)
			}
			if cfg.MinVersion < 0x0303 {
				t.Errorf("MinVersion = %#x, want at least TLS 1.2", cfg.MinVersion)
			}
			if hc.Timeout != elbHTTPTimeout {
				t.Errorf("Timeout = %v, want %v", hc.Timeout, elbHTTPTimeout)
			}
		})
	}
}

func TestRequireHTTPS(t *testing.T) {
	tests := []struct {
		url     string
		wantErr bool
	}{
		{"https://iam.eu-de.otc.t-systems.com/v3", false},
		{"http://iam.example.com/v3", true},
		{"iam.example.com/v3", true},
		{"", true},
		{"://bad", true},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			if err := requireHTTPS(tt.url); (err != nil) != tt.wantErr {
				t.Errorf("requireHTTPS(%q) = %v, wantErr %v", tt.url, err, tt.wantErr)
			}
		})
	}
}
