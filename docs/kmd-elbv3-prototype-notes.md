# KMD ELB v3 API load balancer: prototype notes (ADR-0302)

Known limits of the prototype, recorded and not fixed here.

- A pool mismatch (listener default pool differs from the recorded pool) blocks repair until fixed by hand.
- A part created but not yet persisted when the cluster is deleted leaks the EIP.
- The v1beta1 `ConvertFrom` now adds the conversion-data annotation to all objects.
- IAM auth is built per call, not cached.
- Members on ports other than 6443 are ignored by the sweep.
- The identity marker (cluster name and UID in descriptions and names) can be spoofed by a same-project principal with ELB or VPC rights.
- Rights to patch the OpenStackCluster status imply delete-by-id: Delete and the sweep act on the ids recorded there.
- The controller `--sync-period` default is 10m; it bounds how fast a missing part is recreated, and the computing-stack wiring sets it explicitly.
- A non-deleting Machine without a member IP keeps members that match no Machine for 30 minutes (by creationTimestamp), then counts as having no member.
- A deleting Machine without a recorded member IP is matched to a member by the addresses on its OpenStackMachine status: its deletion is held while such a member exists and no other CAPI-Ready Machine holds the floor; with no such member (or no address) it is not held.
