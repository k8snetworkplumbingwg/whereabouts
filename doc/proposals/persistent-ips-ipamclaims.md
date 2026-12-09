# Persistent IPs for KubeVirt VMs via IPAMClaim

Status: **Proposed**.

KubeVirt VMs on a Multus network that uses Whereabouts lose their address when
the `virt-launcher` pod is recreated. The allocation is stored against the pod,
and the IP control loop frees it on pod deletion. This proposal makes
Whereabouts honor an existing `IPAMClaim` so the address stays with the claim
instead of the pod. KubeVirt already creates those claims through
[kubevirt/ipam-extensions](https://github.com/kubevirt/ipam-extensions) OVN-Kubernetes
already honors them. Whereabouts should do the same, with no KubeVirt API change.

## Goal

Keep the same address across VM stop/start and live migration by implementing
the `IPAMClaim` contract from
[k8snetworkplumbingwg/ipamclaims](https://github.com/k8snetworkplumbingwg/ipamclaims).
Pods that do not reference a claim keep today's behavior.

## Non-goals

Whereabouts does not create or delete `IPAMClaim` objects. A controller owned
by the workload does that. One claim covers one network interface. A VM with
several interfaces that must keep their addresses has one claim per interface.
Whereabouts only looks at claims for networks it manages. An OVN claim is not
a Whereabouts claim.

No new Whereabouts API and no KubeVirt API change.

## Background

`cmd/whereabouts.go` allocates and releases through
`pkg/storage/kubernetes/ipam.go`. The reservation identity is the pod
(`namespace/name`), stored on `IPPool.Spec.Allocations` and, when overlapping
ranges are enabled, on `OverlappingRangeIPReservation`. The control loop frees
those rows when the pod is deleted. That is why a new launcher pod gets a new
address.

## Design

### How Whereabouts allocates with an IPAMClaim

An `IPAMClaim` (`k8s.cni.cncf.io/v1alpha1`) has:

- `spec.network`: the network this claim is for.
- `spec.interface`: the pod interface name. Whoever creates the claim sets it.
  Whereabouts does not read it from the NetworkAttachmentDefinition, where the
  interface name is optional.
- `status.ips`: the addresses to keep. Empty until the first successful
  allocation.
- `status.ownerPod`: the pod currently using the claim.

The claim is per pod, so it is not part of the NetworkAttachmentDefinition.
Multus passes that definition on stdin and the pod identity in `CNI_ARGS`.
The whereabouts plugin uses the pod name and namespace to read the pod, and
takes `ipam-claim-reference` from the network-selection element for this
attachment. If stdin also carries the field, it must be the same name. No name
means today's pod-scoped allocation. A missing claim, an invalid name, or two
different names fails the ADD and writes nothing. The value is the claim's
`metadata.name` in the pod namespace.

On CNI ADD, when that name is present, the whereabouts plugin:

1. Loads the claim in the pod's namespace. There is no cross-namespace lookup.
2. Requires `spec.network` to match this attachment. If `spec.interface` is
   set and differs from this interface, fails the ADD and writes nothing. An
   empty `spec.interface` is not a conflict.
3. If `status.ips` is already set, reserves those addresses for the new pod.
   Otherwise allocates one address per configured range: one address for a
   single stack, or the IPv4 address and the IPv6 address for dual stack. Each
   range is its own IPPool (`network_name` plus the range).
4. Writes `status.ips` and `status.ownerPod` only after every configured range
   has a reservation. If any range cannot be allocated, fails the ADD and
   leaves `status.ips` unchanged.

On CNI DEL, the same plugin does not free a reservation tagged with a claim.

### Changes to IPPool (`whereabouts.cni.cncf.io`)

Two fields are added to each allocation:

- `ipamclaimuid` is `metadata.uid`. This is the owner. A new object with the
  same name has a new UID and must not inherit the address.
- `ipamclaimref` is `namespace/name`. It lets an operator see which claim the
  row belongs to, and lets the controller `Get` that object. It is not a
  second ownership key.

```yaml
spec:
  range: 198.51.100.0/24
  allocations:
    "12":
      ipamclaimref: workloads/worker-0-storage
      ipamclaimuid: "<the claim's metadata.uid>"
```

`PodRef` stays the pod reference. Rows with no claim fields stay pod-scoped.
When overlapping ranges are enabled, the overlapping reservation carries the
same claim UID as the pool row. It is not overwritten while a pod already
holds that IP.

### Reconciler

The whereabouts CNI plugin runs for pod ADD and DEL. It is not invoked when
the IPAMClaim object is deleted.

A controller shipped with Whereabouts frees the pool rows, and the matching
overlapping-range reservation, whose `ipamclaimuid` no longer exists. That covers a claim delete the controller missed while it was down.
It starts from Whereabouts pool rows, not from every IPAMClaim in the cluster,
so a claim for another network is never considered. It does not rewrite
`status.ips`.

Deleting the claim frees the row even if a pod still has the address
configured. The address can then be given to another attachment. The workload
controller must delete the claim only after that pod's network teardown.
Whereabouts does not keep a reservation for a claim that is already gone. If
the claim lookup hits an API error, the controller retries and does not
release.

### RBAC

The Whereabouts daemon and controller need `get`, `list`, and `watch` on
`ipamclaims`, and `get` and `update` on `ipamclaims/status`. The IPAMClaim CRD
is installed with Whereabouts. If the CRD or those permissions are missing, an
ADD that names a claim fails. It does not fall back to a normal allocation.

### Lifecycle

1. The workload controller, not Whereabouts, creates an `IPAMClaim` with empty
   `status.ips` and sets `ipam-claim-reference` on the pod.
2. The first ADD allocates, tags the pool row with the claim UID and name, and
   writes `status.ips` only once every configured range has a reservation.
3. Deleting the pod does not free that row.
4. A replacement pod with the same claim gets the same address, including while
   the first pod still exists. That overlap is the live-migration case: the
   new pod is up on another node before the old one is removed. The pool row
   stays on the same claim UID and then points at the new pod. The claim still
   lists the original addresses.
5. Deleting the claim frees the pool row and the overlapping reservation, even
   if a pod still exists. The workload controller deletes the claim only after
   that pod's network teardown.

The implementation PR adds this as an e2e test in the whereabouts repo, with
no KubeVirt. It keeps the claimed IP when the first pod is removed after its
replacement starts:

1. Start a pod that references an IPAMClaim and record its IP.
2. Start a second pod on another node with the same claim while the first pod
   still exists.
3. The second pod receives the same IP.
4. Delete the first pod and wait for its network teardown.
5. The IPPool entry still belongs to the same claim UID and points at the
   second pod.
6. The claim still lists the original IP.

### Rollout

Ship the CRD and RBAC together with the claim-aware binaries. To remove the
feature, delete the claims and wait until this controller has freed their pool
rows, then roll back the binaries, then remove the IPAMClaim CRD. Rolling back
first would let the old garbage collector free a claim-backed address while
`status.ips` still names it. Pod-scoped allocations are left as they are.
