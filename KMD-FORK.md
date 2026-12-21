# cluster-api-provider-tcloud: KMD fork of cluster-api-provider-openstack (T Cloud)

Tracking item: AB#168580. Strategy: KMD fork strategy B (`docs/fork-strategy.md` in ddip-icp-v2).

- **Name:** the repo is `KMD-Digital-Platform/cluster-api-provider-tcloud` (renamed from `cluster-api-provider-openstack`); the Go module path and upstream remote stay `kubernetes-sigs/cluster-api-provider-openstack`.
- **Scope:** the patches below, including the T Cloud ELB v3 API load balancer (patch 4, ADR-0302).
- **Base:** upstream `v0.15.2` (`2c9f42c4`).
- **Integration branch:** `v0.15.2-kmd`. `main` is a pristine mirror of `upstream/main` and is never edited.
- **Image:** `ghcr.io/kmd-digital-platform/cluster-api-provider-tcloud:<tag>` (linux/amd64 only: our clusters are amd64), built by `.github/workflows/kmd-build-docker-image.yml` on tag push; pull requests build without pushing.

## Patches (product fixes, upstreamable; 1 to 3 one commit each, 4 a series)

1. `tcloud: fall back to the parent endpoint for version discovery`: T Cloud serves no version document at the project-scoped endpoint (404 or non-300 3xx); retry one path segment up.
2. `tcloud: treat 404 from the Neutron extension list as trunk unsupported`: T Cloud returns 404 for that call; treat as "no trunk support" rather than failing reconcile.
3. `tcloud: omit empty imageRef and false config_drive from the server create body`: T Cloud rejects those fields in the create request.

4. `kmd: ELB v3 API load balancer` (ADR-0302; released as `v0.15.2-kmd.3`): `spec.apiServer.managedLoadBalancer.backend: elbv3` with an `elb` block (v1beta2) creates, adopts and deletes the API server load balancer, its elastic IP, listener, pool and health monitor on T Cloud ELB v3, and keeps the control-plane Machines as pool members. It changes the CRDs (`apiServer.managedLoadBalancer.elb`, status `apiServerElb`), so the CAPI operator must read the fork's component manifests, not upstream's `v0.15.2` ones. Code: `pkg/cloud/services/elbv3`, `pkg/clients/elb.go`, `controllers/elbv3_members.go`. Security, from the review of 2026-12: adoption by the identity marker also needs the part name (the marker format is unchanged and pinned), the manager role has only `get;patch` on `openstackclusters/status`, the ELB client applies `verify` and the cacert of the cloud and requires an https `auth_url`. Known limits: `docs/kmd-elbv3-prototype-notes.md`. Delete logs each step (task 168715).
   - Drift note: regenerating moved the registration of `Convert_v1beta2_APIServerLoadBalancer_To_v1beta1` from `AddGeneratedConversionFunc` to `AddConversionFunc` in `api/v1beta1/zz_generated.conversion.go`; leftover drift from this patch (manual function at `api/v1beta1/conversion.go:711`, not regenerated then), no behaviour change.

5. `kmd: volume metadata on block device volumes` (ADR-0316): optional `metadata` on `BlockDeviceVolume` (root and additional volumes, v1beta1 and v1beta2) is passed as Cinder volume metadata on create, for the T Cloud EVS encryption keys `__system__encrypted` and `__system__cmkid`. Branch `kmd/root-volume-metadata`, untagged.
   - Known limit: an existing volume with the same name is reused without the requested metadata (the upstream found-by-name path compares size only), so a node can boot on an unencrypted root disk with no error; the ADR-0316 exit test must check NEW volumes only.

The workflow and this file are fork-local (build/CI) and are never contributed upstream.

## Tags

`v<ver>-kmd.N`, immutable; `v0.15.2-kmd.1` has **no image** (its workflow failed pulling the QEMU helper from Docker Hub), use `v0.15.2-kmd.2` or later, cut on the integration branch (e.g. `v0.15.2-kmd.1`); `-rcM` suffix for pre-releases. Infra pins a tag, never a branch.

```
git tag v0.15.2-kmd.N v0.15.2-kmd && git push origin v0.15.2-kmd.N
```

## Rebase onto a new upstream release

```
git fetch upstream --tags
git checkout -b v<newver>-kmd v0.15.2-kmd
git rebase --onto v<newver> v0.15.2 v<newver>-kmd
# fix conflicts, go build ./... && go test ./pkg/utils/openstack/... ./pkg/cloud/services/networking/... ./pkg/cloud/services/compute/...
git checkout main && git merge --ff-only upstream/main
```
