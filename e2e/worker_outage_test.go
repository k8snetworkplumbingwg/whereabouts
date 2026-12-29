package whereabouts_e2e

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"path"
	"time"

	. "github.com/onsi/ginkgo"
	. "github.com/onsi/gomega"

	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"

	wbtestclient "github.com/k8snetworkplumbingwg/whereabouts/e2e/client"
	wbstorage "github.com/k8snetworkplumbingwg/whereabouts/pkg/storage/kubernetes"
)

const nad = `apiVersion: k8s.cni.cncf.io/v1
kind: NetworkAttachmentDefinition
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  config: |
    {
      "cniVersion": "0.3.0",
      "disableCheck": true,
      "plugins": [
        {
          "type": "macvlan",
          "master": "eth0",
          "mode": "bridge",
          "ipam": {
            "type": "whereabouts",
            "leader_lease_duration": 1500,
            "leader_renew_deadline": 1000,
            "leader_retry_period": 500,
            "range": "%[3]s",
            "ipRanges": [],
            "log_level": "debug",
            "log_file": "/tmp/wb",
            "network_name": "%[1]s",
            "enable_overlapping_ranges": true
          }
        }
      ]
    }
`

const ds = `apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  selector:
    matchLabels:
      app: %[1]s
  template:
    metadata:
      labels:
        app: %[1]s
      annotations:
        k8s.v1.cni.cncf.io/networks: %[1]s
    spec:
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
            - matchExpressions:
              - key: node-role.kubernetes.io/control-plane
                operator: DoesNotExist
      containers:
      - name: pause
        image: registry.k8s.io/pause:3.10
`

var _ = Describe("Worker outage", func() {
	var (
		clientInfo   *wbtestclient.ClientInfo
		workerToStop core.Node
		workerCount  int
		namespace    string
		name         string
	)

	BeforeEach(func() {
		name = fmt.Sprintf("wa-worker-outage-%d", GinkgoRandomSeed())
		namespace = name

		loader := clientcmd.NewDefaultClientConfigLoadingRules()
		kubeconfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loader, &clientcmd.ConfigOverrides{})

		config, err := kubeconfig.ClientConfig()
		Expect(err).NotTo(HaveOccurred())
		clientInfo, err = wbtestclient.NewClientInfo(config)
		Expect(err).NotTo(HaveOccurred())

		nodes, err := clientInfo.Client.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{
			LabelSelector: "!node-role.kubernetes.io/control-plane,!node-role.kubernetes.io/master",
			FieldSelector: "spec.unschedulable=false",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(nodes.Items).NotTo(BeEmpty(), "at least one schedulable worker is required")
		workerCount = len(nodes.Items)
		workerToStop = nodes.Items[0]

		_, err = clientInfo.Client.CoreV1().Namespaces().Create(context.Background(), &core.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
		}, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		Expect(clientInfo.Client.CoreV1().Namespaces().Delete(context.Background(), namespace, metav1.DeleteOptions{})).To(Succeed())
	})

	It("reclaims allocations from deleted pods while their worker is offline", func() {
		const ipRange = "10.40.0.0/24"
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		options := metav1.PatchOptions{FieldManager: "whereabouts-e2e"}

		By("applying the NAD")
		nadYAML := fmt.Sprintf(nad, name, namespace, ipRange)
		_, err := clientInfo.NetClient.NetworkAttachmentDefinitions(namespace).Patch(ctx, name, types.ApplyPatchType, []byte(nadYAML), options)
		Expect(err).NotTo(HaveOccurred())

		By("applying the DaemonSet")
		daemonSets := clientInfo.Client.AppsV1().DaemonSets(namespace)
		dsYAML := fmt.Sprintf(ds, name, namespace)
		applied, err := daemonSets.Patch(ctx, name, types.ApplyPatchType, []byte(dsYAML), options)
		Expect(err).NotTo(HaveOccurred())

		By("waiting for the DaemonSet rollout")
		Eventually(func() (bool, error) {
			current, err := daemonSets.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			status := current.Status
			return status.ObservedGeneration >= applied.Generation &&
				status.DesiredNumberScheduled > 0 &&
				status.UpdatedNumberScheduled == status.DesiredNumberScheduled &&
				status.NumberAvailable == status.DesiredNumberScheduled, nil
		}, 2*time.Minute, time.Second).Should(BeTrue(), "waiting for DaemonSet %s before stopping %s", name, workerToStop.Name)

		By(fmt.Sprintf("checking that the IP pool has %d allocations", workerCount))
		poolName := wbstorage.IPPoolName(wbstorage.PoolIdentifier{IpRange: ipRange, NetworkName: name})
		pools := clientInfo.WbClient.WhereaboutsV1alpha1().IPPools(ipPoolNamespace)
		pool, err := pools.Get(ctx, poolName, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(pool.Spec.Allocations).To(HaveLen(workerCount))

		By("stopping the worker")
		providerID, err := url.Parse(workerToStop.Spec.ProviderID)
		Expect(err).NotTo(HaveOccurred())
		switch provider, runtime := providerID.Scheme, providerID.Host; {
		case provider == "kind" && runtime == "docker",
			provider == "kind" && runtime == "podman",
			provider == "kind" && runtime == "nerdctl":
			container := path.Base(providerID.Path)

			defer func() {
				By("restarting the worker")
				recoveryCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()

				output, err := exec.CommandContext(recoveryCtx, runtime, "start", "--", container).CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), "starting worker %s: %s", container, output)

				// TODO: Wait for the restarted worker to become Ready.
			}()
			output, err := exec.CommandContext(ctx, runtime, "stop", "--time", "0", "--", container).CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "stopping worker %s: %s", container, output)
		default:
			Fail(fmt.Sprintf("unknown provider ID %q for node %s", workerToStop.Spec.ProviderID, workerToStop.Name))
		}

		By("deleting the DaemonSet and its pods")
		propagation := metav1.DeletePropagationForeground
		Expect(daemonSets.Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &propagation})).To(Succeed())

		By("waiting for the IP allocations to be released")
		Eventually(func() (int, error) {
			pool, err := pools.Get(ctx, poolName, metav1.GetOptions{})
			if err != nil {
				return 0, err
			}
			return len(pool.Spec.Allocations), nil
		}, 30*time.Second, time.Second).Should(BeZero(), "remaining allocations in IPPool %s", poolName)
	})
})
