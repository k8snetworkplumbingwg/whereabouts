package ipamclaim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	ipamclaimsv1alpha1 "github.com/k8snetworkplumbingwg/ipamclaims/pkg/crd/ipamclaims/v1alpha1"
	ipamclaimsclient "github.com/k8snetworkplumbingwg/ipamclaims/pkg/crd/ipamclaims/v1alpha1/apis/clientset/versioned"
	nadv1 "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	nadutils "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/utils"

	"github.com/k8snetworkplumbingwg/whereabouts/pkg/logging"
	wbtypes "github.com/k8snetworkplumbingwg/whereabouts/pkg/types"
)

const (
	// podResolveTimeout bounds how long ADD waits for a newly created pod to appear.
	// It stays inside the storage request budget so a missing pod does not consume
	// the whole allocation timeout.
	podResolveTimeout = 2 * time.Second
	podGetTimeout     = 1 * time.Second
	podRetryInterval  = 200 * time.Millisecond

	// claimStatusRetryInterval is the pause between status-write attempts.
	claimStatusRetryInterval = 200 * time.Millisecond
)

// ResolveFromPodAnnotation looks up the pod and reads IPAMClaimReference from its
// network-selection elements when the config does not already carry a claim ref.
// This matches ipam-extensions / OVN-Kubernetes wiring.
func ResolveFromPodAnnotation(ctx context.Context, clientset kubernetes.Interface, ipamConf *wbtypes.IPAMConfig, ifName string) error {
	if ipamConf == nil || ipamConf.HasIPAMClaim() || clientset == nil {
		return nil
	}
	if ipamConf.PodName == "" || ipamConf.PodNamespace == "" {
		return nil
	}

	// During early pod sandbox creation, the Pod may not be readable from the API yet.
	// Retry NotFound for a bounded amount of time so we can resolve the IPAMClaim reference.
	// (The CNI ADD path can succeed even if claim resolution fails; that would leave
	// claim-backed allocations untagged.)
	var pod *corev1.Pod
	deadline := time.Now().Add(podResolveTimeout)
	for {
		if errors.Is(ctx.Err(), context.Canceled) {
			return fmt.Errorf("context cancelled while resolving IPAMClaim for pod %s/%s: %w", ipamConf.PodNamespace, ipamConf.PodName, ctx.Err())
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			logging.Debugf("Giving up resolving IPAMClaim: pod %s/%s not found", ipamConf.PodNamespace, ipamConf.PodName)
			return nil
		}
		attemptCtx, attemptCancel := context.WithTimeout(ctx, podGetTimeout)
		p, err := clientset.CoreV1().Pods(ipamConf.PodNamespace).Get(attemptCtx, ipamConf.PodName, metav1.GetOptions{})
		attemptCancel()
		if err == nil {
			pod = p
			break
		}
		if apierrors.IsNotFound(err) || errors.Is(err, context.DeadlineExceeded) {
			logging.Debugf("Pod %s/%s not found while resolving IPAMClaim; retrying", ipamConf.PodNamespace, ipamConf.PodName)
			select {
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.Canceled) {
					return fmt.Errorf("context cancelled while resolving IPAMClaim for pod %s/%s: %w", ipamConf.PodNamespace, ipamConf.PodName, ctx.Err())
				}
				logging.Debugf("Giving up resolving IPAMClaim: pod %s/%s not found", ipamConf.PodNamespace, ipamConf.PodName)
				return nil
			case <-time.After(podRetryInterval):
			}
			continue
		}
		return fmt.Errorf("failed to get pod %s/%s for IPAMClaim resolution: %w", ipamConf.PodNamespace, ipamConf.PodName, err)
	}

	claimName, err := ClaimNameFromPod(pod, ipamConf.Name, ifName)
	if err != nil {
		return err
	}
	if claimName == "" {
		logging.Debugf("No IPAMClaimReference found in pod %s/%s for network=%q ifName=%q", pod.Namespace, pod.Name, ipamConf.Name, ifName)
		return nil
	}

	ipamConf.IPAMClaimReference = claimName
	if ipamConf.IPAMClaimNamespace == "" {
		ipamConf.IPAMClaimNamespace = ipamConf.PodNamespace
	}
	logging.Debugf("Resolved IPAMClaim reference %q from pod network-selection annotation", ipamConf.GetIPAMClaimRef())
	return nil
}

// ClaimNameFromPod extracts the IPAMClaim name for the given network/interface.
func ClaimNameFromPod(pod *corev1.Pod, networkName, ifName string) (string, error) {
	if pod == nil {
		return "", nil
	}
	elements, err := nadutils.ParsePodNetworkAnnotation(pod)
	if err != nil {
		var noNet *nadv1.NoK8sNetworkError
		if errors.As(err, &noNet) {
			return "", nil
		}
		return "", fmt.Errorf("failed to parse pod network annotation: %w", err)
	}
	logging.Debugf("Parsed %d NSE elements for pod %s/%s (network=%q ifName=%q)", len(elements), pod.Namespace, pod.Name, networkName, ifName)
	for _, el := range elements {
		if el == nil {
			continue
		}
		logging.Debugf("NSE element name=%q ifaceReq=%q claimRef=%q", el.Name, el.InterfaceRequest, el.IPAMClaimReference)
	}
	return ReferenceFromNetworkSelectionElements(elements, networkName, ifName), nil
}

// ParseClaimIPs converts IPAMClaim status.ips into net.IP values.
func ParseClaimIPs(claim *ipamclaimsv1alpha1.IPAMClaim) []net.IP {
	if claim == nil {
		return nil
	}
	var ips []net.IP
	for _, s := range claim.Status.IPs {
		if ip := net.ParseIP(s); ip != nil {
			ips = append(ips, ip)
		}
	}
	return ips
}

// GetClaim fetches an IPAMClaim by namespace/name from IPAMConfig.
func GetClaim(ctx context.Context, client ipamclaimsclient.Interface, ipamConf wbtypes.IPAMConfig) (*ipamclaimsv1alpha1.IPAMClaim, error) {
	if !ipamConf.HasIPAMClaim() || client == nil {
		return nil, nil
	}
	ns := ipamConf.IPAMClaimNamespace
	if ns == "" {
		ns = ipamConf.PodNamespace
	}
	return client.K8sV1alpha1().IPAMClaims(ns).Get(ctx, ipamConf.IPAMClaimReference, metav1.GetOptions{})
}

// PersistClaimIPs writes allocated addresses and ownerPod onto the IPAMClaim status.
// onBackoff, when set, is called once if the first write fails and further attempts
// are required before status.ips is persisted. The caller context bounds the wait.
func PersistClaimIPs(ctx context.Context, client ipamclaimsclient.Interface, ipamConf wbtypes.IPAMConfig, allocated []net.IPNet, onBackoff func()) error {
	if !ipamConf.HasIPAMClaim() || client == nil || len(allocated) == 0 {
		return nil
	}

	backoffSent := false
	for {
		err := persistClaimIPsOnce(ctx, client, ipamConf, allocated)
		if err == nil {
			return nil
		}
		if isTerminalClaimStatusError(err) || ctx.Err() != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("persisting IPs on IPAMClaim %s: %w", ipamConf.GetIPAMClaimRef(), ctx.Err())
			}
			return err
		}
		logging.Debugf("failed to persist IPs on IPAMClaim %s: %v; retrying", ipamConf.GetIPAMClaimRef(), err)
		if !backoffSent && onBackoff != nil {
			onBackoff()
			backoffSent = true
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("persisting IPs on IPAMClaim %s: %w", ipamConf.GetIPAMClaimRef(), ctx.Err())
		case <-time.After(claimStatusRetryInterval):
		}
	}
}

func persistClaimIPsOnce(ctx context.Context, client ipamclaimsclient.Interface, ipamConf wbtypes.IPAMConfig, allocated []net.IPNet) error {
	ns := ipamConf.IPAMClaimNamespace
	if ns == "" {
		ns = ipamConf.PodNamespace
	}

	claim, err := client.K8sV1alpha1().IPAMClaims(ns).Get(ctx, ipamConf.IPAMClaimReference, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get IPAMClaim %s/%s: %w", ns, ipamConf.IPAMClaimReference, err)
	}

	ipStrs := make([]string, 0, len(allocated))
	for _, ipn := range allocated {
		if ipn.IP != nil {
			ipStrs = append(ipStrs, ipn.IP.String())
		}
	}

	claim.Status.IPs = unionStrings(claim.Status.IPs, ipStrs)
	claim.Status.OwnerPod = &ipamclaimsv1alpha1.OwnerPod{Name: ipamConf.PodName}

	updated, err := client.K8sV1alpha1().IPAMClaims(ns).UpdateStatus(ctx, claim, metav1.UpdateOptions{})
	if err == nil {
		logging.Debugf("Persisted IPs %v on IPAMClaim %s/%s (resourceVersion %s)", updated.Status.IPs, ns, claim.Name, updated.ResourceVersion)
		return nil
	}
	if apierrors.IsConflict(err) {
		return err
	}
	logging.Debugf("UpdateStatus failed (%v); attempting status merge patch", err)
	return patchClaimStatus(ctx, client, ns, claim.Name, claim.ResourceVersion, claim.Status, ipamConf.PodName)
}

func patchClaimStatus(ctx context.Context, client ipamclaimsclient.Interface, ns, name, resourceVersion string, status ipamclaimsv1alpha1.IPAMClaimStatus, ownerPod string) error {
	// Merge patch creates missing status fields and leaves unspecified fields
	// (such as conditions) in place. resourceVersion makes the write conditional.
	status.OwnerPod = &ipamclaimsv1alpha1.OwnerPod{Name: ownerPod}
	patchData, err := json.Marshal(map[string]interface{}{
		"metadata": map[string]string{"resourceVersion": resourceVersion},
		"status":   status,
	})
	if err != nil {
		return err
	}
	_, err = client.K8sV1alpha1().IPAMClaims(ns).Patch(ctx, name, types.MergePatchType, patchData, metav1.PatchOptions{}, "status")
	return err
}

func isTerminalClaimStatusError(err error) bool {
	return apierrors.IsNotFound(err) || apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || apierrors.IsBadRequest(err) || apierrors.IsInvalid(err)
}

func unionStrings(existing, extra []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(extra))
	out := make([]string, 0, len(existing)+len(extra))
	for _, s := range append(append([]string{}, existing...), extra...) {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
