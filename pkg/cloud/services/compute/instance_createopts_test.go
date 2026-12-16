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

package compute

import (
	"testing"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/keypairs"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	. "github.com/onsi/gomega"
)

func Test_newServerCreateOpts_body(t *testing.T) {
	rootVolume := []servers.BlockDevice{{
		BootIndex:       0,
		DestinationType: servers.DestinationVolume,
		SourceType:      servers.SourceImage,
		UUID:            "image-id",
		VolumeSize:      50,
	}}
	networks := []servers.Network{{Port: "port-1"}}

	tests := []struct {
		name            string
		configDrive     bool
		imageRef        string
		blockDevices    []servers.BlockDevice
		wantConfigDrive bool
		wantImageRef    bool
	}{
		{name: "boot from volume without config drive omits both", imageRef: "", blockDevices: rootVolume},
		{name: "config drive true is sent", configDrive: true, imageRef: "", blockDevices: rootVolume, wantConfigDrive: true},
		{name: "boot from image sends imageRef and omits config drive", imageRef: "image-id", wantImageRef: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			spec := &InstanceSpec{Name: "vm", FlavorID: "flavor", ConfigDrive: tt.configDrive}

			envelope, err := keypairs.CreateOptsExt{
				CreateOptsBuilder: newServerCreateOpts(spec, tt.imageRef, networks, tt.blockDevices),
				KeyName:           "key",
			}.ToServerCreateMap()
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(envelope).To(HaveKey("server"))
			body, ok := envelope["server"].(map[string]any)
			g.Expect(ok).To(BeTrue())

			if tt.wantConfigDrive {
				g.Expect(body).To(HaveKeyWithValue("config_drive", true))
			} else {
				g.Expect(body).NotTo(HaveKey("config_drive"))
			}
			if tt.wantImageRef {
				g.Expect(body).To(HaveKeyWithValue("imageRef", tt.imageRef))
			} else {
				g.Expect(body).NotTo(HaveKey("imageRef"))
			}
			g.Expect(body).To(HaveKeyWithValue("key_name", "key"))
			g.Expect(body).To(HaveKeyWithValue("flavorRef", "flavor"))
		})
	}
}
