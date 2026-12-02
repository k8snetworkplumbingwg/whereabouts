# Persistent IPs for KubeVirt VMs via IPAMClaim

Status: **Proposed**. Implementation follows in
[whereabouts#742](https://github.com/k8snetworkplumbingwg/whereabouts/pull/742).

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

On CNI ADD, if the attachment names a claim:

1. Read the claim name and load the claim in the pod's namespace. There is no
   cross-namespace lookup.
2. `spec.network` must match this attachment. If `spec.interface` is set, it
   must match this interface. Otherwise fail the ADD and write nothing.
3. If `status.ips` is already set, reserve those addresses again for the new
   pod. Otherwise allocate one address per range in this IPAM config. The usual
   case is one IPv4 range and one IPv6 range. Each range is its own IPPool
   (`network_name` plus the range). The allocation is stored in that pool.
4. After the pool reservation exists, write `status.ips` and `status.ownerPod`.
   Do not publish a partial set.

On CNI DEL, a reservation tagged with a claim is kept. The address is released
only when the claim itself is gone.

### How the claim name is passed

Any component that attaches the pod may set `ipam-claim-reference` to the claim
name. Whereabouts reads that name from the CNI configuration and if it is not
there, from the pod's network-selection annotation. No name means today's
pod-scoped allocation. A present but invalid name or two different names,
fails the ADD. The value is the claim name only, not `namespace/name`.

### What is stored on the pool

The pool row records the claim name and the claim UID. The UID is what makes a
recreated claim a different owner: same name, new object, must not inherit the
old address.

```yaml
spec:
  range: 198.51.100.0/24
  allocations:
    "12":
      ipamclaimref: workloads/worker-0-storage
      ipamclaimuid: "<the claim's metadata.uid>"
```

`PodRef` stays the pod reference. Rows with no claim fields stay pod-scoped.

### Reconciler

The CNI binary only adds and deletes. A controller keeps the claim and the pool
in line, including after a missed delete event.

It repairs a claim only when `spec.network` is a Whereabouts network. Claims
for any other provider are ignored, so their addresses are not reserved here.
If the network cannot be read because of an API error, retry and do not
release.

The pool row is the allocation. `status.ips` is written only when every
configured range has a reservation. The controller does not take an address
that another live claim, or a live pod, already holds. When overlapping ranges
are enabled, the overlapping reservation follows the pool row for the same
claim and UID. It is not overwritten when a pod already holds that IP. When
the claim is gone, the controller frees the pool row and the overlapping
reservation.

### RBAC

The Whereabouts daemon and controller need `get`, `list`, and `watch` on
`ipamclaims`, and `get` and `update` on `ipamclaims/status`. The IPAMClaim CRD
is installed with Whereabouts. If the CRD or those permissions are missing, an
ADD that names a claim fails. It does not fall back to a normal allocation.

### Lifecycle

1. A controller creates an `IPAMClaim` with empty `status.ips` and sets
   `ipam-claim-reference` on the pod.
2. The first ADD allocates, tags the pool row with the claim name and UID, and
   writes `status.ips`.
3. Deleting the pod does not free that row.
4. A replacement pod with the same claim gets the same address, including while
   the first pod still exists. That overlap is the live-migration case: the
   new pod is up on another node before the old one is removed. The pool row
   stays on the same claim UID and then points at the new pod. The claim still
   lists the original addresses.
5. Deleting the claim frees the pool row and the overlapping reservation.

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
