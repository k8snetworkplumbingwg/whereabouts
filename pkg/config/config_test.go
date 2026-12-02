package config

import (
	nativeerrors "errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo"
	. "github.com/onsi/gomega"

	"github.com/k8snetworkplumbingwg/whereabouts/pkg/types"
)

func TestAllocate(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "cmd")
}

var _ = Describe("Allocation operations", func() {
	var tmpDir string

	BeforeEach(func() {
		var err error
		tmpDir, err = os.MkdirTemp("", "whereabouts")
		Expect(err).NotTo(HaveOccurred())
	})

	AfterEach(func() {
		Expect(os.RemoveAll(tmpDir)).To(Succeed())
	})

	It("can load a basic config", func() {

		conf := `{
      "cniVersion": "0.3.1",
      "name": "mynet",
      "type": "ipvlan",
      "master": "foo0",
        "ipam": {
          "type": "whereabouts",
          "log_file" : "/tmp/whereabouts.log",
          "log_level" : "debug",
          "kubernetes": {
            "kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
          },
          "range": "192.168.1.5-192.168.1.25/24",
          "gateway": "192.168.10.1"
        }
      }`

		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(conf), 0755)).To(Succeed())

		ipamconfig, _, err := LoadIPAMConfig([]byte(conf), "", confPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamconfig.LogLevel).To(Equal("debug"))
		Expect(ipamconfig.LogFile).To(Equal("/tmp/whereabouts.log"))
		Expect(ipamconfig.IPRanges[0].Range).To(Equal("192.168.1.0/24"))
		Expect(ipamconfig.IPRanges[0].RangeStart).To(Equal(net.ParseIP("192.168.1.5")))
		Expect(ipamconfig.IPRanges[0].RangeEnd).To(Equal(net.ParseIP("192.168.1.25")))
		Expect(ipamconfig.Gateway).To(Equal(net.ParseIP("192.168.10.1")))
		Expect(ipamconfig.LeaderLeaseDuration).To(Equal(1500))
		Expect(ipamconfig.LeaderRenewDeadline).To(Equal(1000))
		Expect(ipamconfig.LeaderRetryPeriod).To(Equal(500))

	})

	It("throws an error when no flat-files are found", func() {
		_, _, err := GetFlatIPAM(true, &types.IPAMConfig{})
		Expect(err).To(MatchError(NewConfigFileNotFoundError()))
	})

	It("can load a global flat-file config", func() {

		globalconf := `{
      "datastore": "kubernetes",
      "kubernetes": {
        "kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
      },
      "log_file": "/tmp/whereabouts.log",
      "log_level": "debug",
      "gateway": "192.168.5.5"
    }`

		err := os.WriteFile("/tmp/whereabouts.conf", []byte(globalconf), 0755)
		Expect(err).NotTo(HaveOccurred())

		conf := `{
      "cniVersion": "0.3.1",
      "name": "mynet",
      "type": "ipvlan",
      "master": "foo0",
      "ipam": {
        "configuration_path": "/tmp/whereabouts.conf",
        "type": "whereabouts",
        "range": "192.168.2.230/24",
        "range_start": "192.168.2.223",
        "gateway": "192.168.10.1",
        "leader_lease_duration": 3000,
        "leader_renew_deadline": 2000,
        "leader_retry_period": 1000
      }
      }`

		ipamconfig, _, err := LoadIPAMConfig([]byte(conf), "")
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamconfig.LogLevel).To(Equal("debug"))
		Expect(ipamconfig.LogFile).To(Equal("/tmp/whereabouts.log"))
		Expect(ipamconfig.IPRanges[0].Range).To(Equal("192.168.2.0/24"))
		Expect(ipamconfig.IPRanges[0].RangeStart.String()).To(Equal("192.168.2.223"))
		// Gateway should remain unchanged from conf due to preference for primary config
		Expect(ipamconfig.Gateway).To(Equal(net.ParseIP("192.168.10.1")))
		Expect(ipamconfig.Kubernetes.KubeConfigPath).To(Equal("/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"))

		Expect(ipamconfig.LeaderLeaseDuration).To(Equal(3000))
		Expect(ipamconfig.LeaderRenewDeadline).To(Equal(2000))
		Expect(ipamconfig.LeaderRetryPeriod).To(Equal(1000))
	})

	It("overlapping range can be set", func() {
		var globalConf string = `{
			"datastore": "kubernetes",
			"kubernetes": {
				"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
			},
			"log_file": "/tmp/whereabouts.log",
			"log_level": "debug",
			"gateway": "192.168.5.5",
			"enable_overlapping_ranges": false
		}`
		Expect(os.WriteFile("/tmp/whereabouts.conf", []byte(globalConf), 0755)).To(Succeed())

		ipamconfig, _, err := LoadIPAMConfig([]byte(generateIPAMConfWithOverlappingRanges()), "")
		Expect(err).NotTo(HaveOccurred())

		Expect(ipamconfig.OverlappingRanges).To(BeTrue())
	})

	It("overlapping range can be disabled", func() {
		var globalConf string = `{
			"datastore": "kubernetes",
			"kubernetes": {
				"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
			},
			"log_file": "/tmp/whereabouts.log",
			"log_level": "debug",
			"gateway": "192.168.5.5",
			"enable_overlapping_ranges": true
		}`
		Expect(os.WriteFile("/tmp/whereabouts.conf", []byte(globalConf), 0755)).To(Succeed())

		ipamconfig, _, err := LoadIPAMConfig([]byte(generateIPAMConfWithoutOverlappingRanges()), "")
		Expect(err).NotTo(HaveOccurred())

		Expect(ipamconfig.OverlappingRanges).To(BeFalse())
	})

	It("can load a config list", func() {
		conf := `{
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
                    "range": "192.168.1.5-192.168.1.25/24",
                    "gateway": "192.168.10.1",
                    "log_level": "debug",
                    "log_file": "/tmp/whereabouts.log",
					"kubernetes": {
					  "kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
					}
                }
            }
        ]
    }`

		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(conf), 0755)).To(Succeed())

		ipamconfig, err := LoadIPAMConfiguration([]byte(conf), "", confPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamconfig.LogLevel).To(Equal("debug"))
		Expect(ipamconfig.LogFile).To(Equal("/tmp/whereabouts.log"))
		Expect(ipamconfig.IPRanges[0].Range).To(Equal("192.168.1.0/24"))
		Expect(ipamconfig.IPRanges[0].RangeStart).To(Equal(net.ParseIP("192.168.1.5")))
		Expect(ipamconfig.IPRanges[0].RangeEnd).To(Equal(net.ParseIP("192.168.1.25")))
		Expect(ipamconfig.Gateway).To(Equal(net.ParseIP("192.168.10.1")))
		Expect(ipamconfig.LeaderLeaseDuration).To(Equal(1500))
		Expect(ipamconfig.LeaderRenewDeadline).To(Equal(1000))
		Expect(ipamconfig.LeaderRetryPeriod).To(Equal(500))
	})

	It("throws an error when passed a non-whereabouts IPAM config", func() {
		const wrongPluginType = "static"
		conf := fmt.Sprintf(`{
      "cniVersion": "0.3.1",
      "name": "mynet",
      "type": "ipvlan",
      "master": "foo0",
      "ipam": {
        "type": "%s"
      }
      }`, wrongPluginType)

		_, _, err := LoadIPAMConfig([]byte(conf), "")
		Expect(err).To(MatchError(&InvalidPluginError{ipamType: wrongPluginType}))
	})

	It("throws a typed error when passed a config with no IPAM", func() {
		conf := `{
      "cniVersion": "0.3.1",
      "name": "mynet",
      "type": "bridge"
      }`

		_, _, err := LoadIPAMConfig([]byte(conf), "")
		var missingIPAMConfigErr *MissingIPAMConfigError
		Expect(nativeerrors.As(err, &missingIPAMConfigErr)).To(BeTrue())
		Expect(err).To(MatchError("IPAM config missing 'ipam' key"))
	})

	It("allows for leading zeroes in the range in start/end range format", func() {
		conf := `{
      "cniVersion": "0.3.1",
      "name": "mynet",
      "type": "ipvlan",
      "master": "foo0",
        "ipam": {
          "type": "whereabouts",
          "log_file" : "/tmp/whereabouts.log",
          "log_level" : "debug",
          "kubernetes": {
            "kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
          },
          "range": "00192.00168.1.5-000000192.168.1.25/24",
          "gateway": "192.168.10.1"
        }
      }`

		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(conf), 0755)).To(Succeed())

		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "", confPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.IPRanges[0].Range).To(Equal("192.168.1.0/24"))
		Expect(ipamConfig.IPRanges[0].RangeStart).To(Equal(net.ParseIP("192.168.1.5")))
		Expect(ipamConfig.IPRanges[0].RangeEnd).To(Equal(net.ParseIP("192.168.1.25")))
	})

	It("allows for leading zeroes in the range", func() {
		conf := `{
      "cniVersion": "0.3.1",
      "name": "mynet",
      "type": "ipvlan",
      "master": "foo0",
        "ipam": {
          "type": "whereabouts",
          "log_file" : "/tmp/whereabouts.log",
          "log_level" : "debug",
          "kubernetes": {
            "kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
          },
          "range": "00192.00168.1.0/24",
          "gateway": "192.168.10.1"
        }
      }`

		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(conf), 0755)).To(Succeed())

		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "", confPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.IPRanges[0].Range).To(Equal("192.168.1.0/24"))
		Expect(ipamConfig.IPRanges[0].RangeStart).To(Equal(net.ParseIP("192.168.1.0")))
	})

	It("allows for leading zeroes in the range when the start range is provided", func() {
		conf := `{
      "cniVersion": "0.3.1",
      "name": "mynet",
      "type": "ipvlan",
      "master": "foo0",
        "ipam": {
          "type": "whereabouts",
          "log_file" : "/tmp/whereabouts.log",
          "log_level" : "debug",
          "kubernetes": {
            "kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
          },
          "range": "00192.00168.1.0/24",
          "range_start": "00192.00168.1.44",
          "gateway": "192.168.10.1"
        }
      }`

		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(conf), 0755)).To(Succeed())

		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "", confPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.IPRanges[0].Range).To(Equal("192.168.1.0/24"))
		Expect(ipamConfig.IPRanges[0].RangeStart).To(Equal(net.ParseIP("192.168.1.44")))
	})

	It("allows for leading zeroes in the range when the start and end ranges are provided", func() {
		conf := `{
      "cniVersion": "0.3.1",
      "name": "mynet",
      "type": "ipvlan",
      "master": "foo0",
        "ipam": {
          "type": "whereabouts",
          "log_file" : "/tmp/whereabouts.log",
          "log_level" : "debug",
          "kubernetes": {
            "kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
          },
          "range": "00192.00168.1.0/24",
          "range_start": "00192.00168.1.44",
          "range_end": "00192.00168.01.209",
          "gateway": "192.168.10.1"
        }
      }`

		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(conf), 0755)).To(Succeed())

		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "", confPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.IPRanges[0].Range).To(Equal("192.168.1.0/24"))
		Expect(ipamConfig.IPRanges[0].RangeStart).To(Equal(net.ParseIP("192.168.1.44")))
		Expect(ipamConfig.IPRanges[0].RangeEnd).To(Equal(net.ParseIP("192.168.1.209")))
	})

	It("can unmarshall the cronjob expression", func() {
		conf := `{
      "cniVersion": "0.3.1",
      "name": "mynet",
      "type": "ipvlan",
      "master": "foo0",
        "ipam": {
          "type": "whereabouts",
          "log_file" : "/tmp/whereabouts.log",
          "log_level" : "debug",
          "kubernetes": {
            "kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"
          },
          "range": "00192.00168.1.0/24",
          "range_start": "00192.00168.1.44",
          "range_end": "00192.00168.01.209",
          "gateway": "192.168.10.1",
          "reconciler_cron_expression": "30 4 * * *"
        }
      }`

		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(conf), 0755)).To(Succeed())

		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "", confPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.IPRanges[0].Range).To(Equal("192.168.1.0/24"))
		Expect(ipamConfig.IPRanges[0].RangeStart).To(Equal(net.ParseIP("192.168.1.44")))
		Expect(ipamConfig.IPRanges[0].RangeEnd).To(Equal(net.ParseIP("192.168.1.209")))
		Expect(ipamConfig.ReconcilerCronExpression).To(Equal("30 4 * * *"))
	})

	It("errors when an invalid range specified", func() {
		invalidConf := `{
			"cniVersion": "0.3.1",
            "name": "mynet",
			"type": "ipvlan",
			"master": "foo0",
			"ipam": {
				"type": "whereabouts",
				"log_file" : "/tmp/whereabouts.log",
				"log_level" : "debug",
				"range": "192.168.1.5-192.168.2.25/28",
				"gateway": "192.168.10.1"
			}
		}`

		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(invalidConf), 0755)).To(Succeed())

		_, _, err := LoadIPAMConfig([]byte(invalidConf), "", confPath)
		Expect(err).To(MatchError("invalid range start for CIDR 192.168.2.16/28: 192.168.1.5"))
	})

	It("errors when an invalid IPAM struct is specified", func() {
		invalidConf := `{
			"cniVersion": "0.3.1",
            "name": "mynet",
			"type": "ipvlan",
			"master": "foo0",
			"ipam": {
				asdf
			}
		}`
		_, _, err := LoadIPAMConfig([]byte(invalidConf), "")
		Expect(err).To(
			MatchError(
				HavePrefix(
					"LoadIPAMConfig - JSON Parsing Error: invalid character 'a' looking for beginning of object key string")))
	})

	It("parses ipam-claim-reference from the IPAM section", func() {
		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(`{
			"kubernetes": {"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"}
		}`), 0755)).To(Succeed())

		conf := `{
			"cniVersion": "0.3.1",
			"name": "mynet",
			"type": "ipvlan",
			"ipam": {
				"type": "whereabouts",
				"range": "192.168.1.0/24",
				"configuration_path": "` + confPath + `",
				"ipam-claim-reference": "vm-iface0",
				"ipam-claim-namespace": "vms"
			}
		}`
		envArgs := "K8S_POD_NAME=virt-launcher-vm;K8S_POD_NAMESPACE=vms"
		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), envArgs)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.IPAMClaimReference).To(Equal("vm-iface0"))
		Expect(ipamConfig.IPAMClaimNamespace).To(Equal("vms"))
		Expect(ipamConfig.HasIPAMClaim()).To(BeTrue())
		Expect(ipamConfig.GetIPAMClaimRef()).To(Equal("vms/vm-iface0"))
	})

	It("defaults claim namespace to the pod namespace", func() {
		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(`{
			"kubernetes": {"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"}
		}`), 0755)).To(Succeed())

		conf := `{
			"cniVersion": "0.3.1",
			"name": "mynet",
			"type": "ipvlan",
			"ipam": {
				"type": "whereabouts",
				"range": "192.168.1.0/24",
				"configuration_path": "` + confPath + `",
				"ipam-claim-reference": "vm-iface0"
			}
		}`
		envArgs := "K8S_POD_NAME=virt-launcher-vm;K8S_POD_NAMESPACE=tenant-a"
		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), envArgs)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.IPAMClaimReference).To(Equal("vm-iface0"))
		Expect(ipamConfig.IPAMClaimNamespace).To(Equal("tenant-a"))
		Expect(ipamConfig.GetIPAMClaimRef()).To(Equal("tenant-a/vm-iface0"))
	})

	It("reads ipam-claim-reference from top-level net config", func() {
		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(`{
			"kubernetes": {"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"}
		}`), 0755)).To(Succeed())

		conf := `{
			"cniVersion": "0.3.1",
			"name": "mynet",
			"type": "ipvlan",
			"ipam-claim-reference": "top-level-claim",
			"ipam": {
				"type": "whereabouts",
				"range": "192.168.1.0/24",
				"configuration_path": "` + confPath + `"
			}
		}`
		envArgs := "K8S_POD_NAME=pod;K8S_POD_NAMESPACE=ns"
		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), envArgs)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.IPAMClaimReference).To(Equal("top-level-claim"))
		Expect(ipamConfig.IPAMClaimNamespace).To(Equal("ns"))
	})

	It("reads ipam-claim-reference from args.cni", func() {
		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(`{
			"kubernetes": {"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"}
		}`), 0755)).To(Succeed())

		conf := `{
			"cniVersion": "0.3.1",
			"name": "mynet",
			"type": "ipvlan",
			"args": {
				"cni": {
					"ipam-claim-reference": "from-cni-args"
				}
			},
			"ipam": {
				"type": "whereabouts",
				"range": "192.168.1.0/24",
				"configuration_path": "` + confPath + `"
			}
		}`
		envArgs := "K8S_POD_NAME=pod;K8S_POD_NAMESPACE=ns"
		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), envArgs)
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.IPAMClaimReference).To(Equal("from-cni-args"))
	})

	Describe("claim reference precedence", func() {
		It("prefers inline IPAM over the flat file", func() {
			confPath := filepath.Join(tmpDir, "whereabouts.conf")
			Expect(os.WriteFile(confPath, []byte(`{
				"kubernetes": {"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"},
				"ipam-claim-reference": "flat-claim",
				"ipam-claim-namespace": "flat-ns"
			}`), 0755)).To(Succeed())

			conf := `{
				"cniVersion": "0.3.1",
				"name": "mynet",
				"type": "ipvlan",
				"ipam-claim-reference": "top-level-claim",
				"args": {"cni": {"ipam-claim-reference": "args-claim"}},
				"ipam": {
					"type": "whereabouts",
					"range": "192.168.1.0/24",
					"configuration_path": "` + confPath + `",
					"ipam-claim-reference": "inline-claim",
					"ipam-claim-namespace": "inline-ns"
				}
			}`
			ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "K8S_POD_NAME=pod;K8S_POD_NAMESPACE=pod-ns")
			Expect(err).NotTo(HaveOccurred())
			Expect(ipamConfig.IPAMClaimReference).To(Equal("inline-claim"))
			Expect(ipamConfig.IPAMClaimNamespace).To(Equal("inline-ns"))
		})

		It("prefers top-level CNI config over args.cni and the flat file", func() {
			confPath := filepath.Join(tmpDir, "whereabouts.conf")
			Expect(os.WriteFile(confPath, []byte(`{
				"kubernetes": {"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"},
				"ipam-claim-reference": "flat-claim",
				"ipam-claim-namespace": "flat-ns"
			}`), 0755)).To(Succeed())

			conf := `{
				"cniVersion": "0.3.1",
				"name": "mynet",
				"type": "ipvlan",
				"ipam-claim-reference": "top-level-claim",
				"args": {"cni": {"ipam-claim-reference": "args-claim"}},
				"ipam": {
					"type": "whereabouts",
					"range": "192.168.1.0/24",
					"configuration_path": "` + confPath + `"
				}
			}`
			ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "K8S_POD_NAME=pod;K8S_POD_NAMESPACE=pod-ns")
			Expect(err).NotTo(HaveOccurred())
			Expect(ipamConfig.IPAMClaimReference).To(Equal("top-level-claim"))
			Expect(ipamConfig.IPAMClaimNamespace).To(Equal("pod-ns"))
		})

		It("prefers args.cni over the flat file", func() {
			confPath := filepath.Join(tmpDir, "whereabouts.conf")
			Expect(os.WriteFile(confPath, []byte(`{
				"kubernetes": {"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"},
				"ipam-claim-reference": "flat-claim",
				"ipam-claim-namespace": "flat-ns"
			}`), 0755)).To(Succeed())

			conf := `{
				"cniVersion": "0.3.1",
				"name": "mynet",
				"type": "ipvlan",
				"args": {"cni": {"ipam-claim-reference": "args-claim"}},
				"ipam": {
					"type": "whereabouts",
					"range": "192.168.1.0/24",
					"configuration_path": "` + confPath + `"
				}
			}`
			ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "K8S_POD_NAME=pod;K8S_POD_NAMESPACE=pod-ns")
			Expect(err).NotTo(HaveOccurred())
			Expect(ipamConfig.IPAMClaimReference).To(Equal("args-claim"))
			Expect(ipamConfig.IPAMClaimNamespace).To(Equal("pod-ns"))
		})

		It("uses the flat file when no CNI source sets a claim", func() {
			confPath := filepath.Join(tmpDir, "whereabouts.conf")
			Expect(os.WriteFile(confPath, []byte(`{
				"kubernetes": {"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"},
				"ipam-claim-reference": "flat-claim",
				"ipam-claim-namespace": "flat-ns"
			}`), 0755)).To(Succeed())

			conf := `{
				"cniVersion": "0.3.1",
				"name": "mynet",
				"type": "ipvlan",
				"ipam": {
					"type": "whereabouts",
					"range": "192.168.1.0/24",
					"configuration_path": "` + confPath + `"
				}
			}`
			ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "K8S_POD_NAME=pod;K8S_POD_NAMESPACE=pod-ns")
			Expect(err).NotTo(HaveOccurred())
			Expect(ipamConfig.IPAMClaimReference).To(Equal("flat-claim"))
			Expect(ipamConfig.IPAMClaimNamespace).To(Equal("flat-ns"))
		})
	})

	It("leaves claim fields empty when unset (legacy behavior)", func() {
		confPath := filepath.Join(tmpDir, "whereabouts.conf")
		Expect(os.WriteFile(confPath, []byte(`{
			"kubernetes": {"kubeconfig": "/etc/cni/net.d/whereabouts.d/whereabouts.kubeconfig"}
		}`), 0755)).To(Succeed())

		conf := `{
			"cniVersion": "0.3.1",
			"name": "mynet",
			"type": "ipvlan",
			"ipam": {
				"type": "whereabouts",
				"range": "192.168.1.0/24",
				"configuration_path": "` + confPath + `"
			}
		}`
		ipamConfig, _, err := LoadIPAMConfig([]byte(conf), "K8S_POD_NAME=pod;K8S_POD_NAMESPACE=ns")
		Expect(err).NotTo(HaveOccurred())
		Expect(ipamConfig.HasIPAMClaim()).To(BeFalse())
		Expect(ipamConfig.GetIPAMClaimRef()).To(BeEmpty())
	})
})

func generateIPAMConfWithOverlappingRanges() string {
	return `{
		"cniVersion": "0.3.1",
		"name": "mynet",
		"type": "ipvlan",
		"master": "foo0",
		"ipam": {
			"range": "192.168.2.230/24",
			"configuration_path": "/tmp/whereabouts.conf",
			"type": "whereabouts",
			"enable_overlapping_ranges": true
		}
	}`
}

func generateIPAMConfWithoutOverlappingRanges() string {
	return `{
		"cniVersion": "0.3.1",
		"name": "mynet",
		"type": "ipvlan",
		"master": "foo0",
		"ipam": {
			"range": "192.168.2.230/24",
			"configuration_path": "/tmp/whereabouts.conf",
			"type": "whereabouts",
			"enable_overlapping_ranges": false
		}
	}`
}

var _ = Describe("LoadIPAMConfiguration with an empty plugin list", func() {
	It("returns an error instead of panicking when the plugins list is empty, null, or missing", func() {
		for _, conf := range []string{
			`{"cniVersion":"0.3.1","name":"test","plugins":[]}`,
			`{"cniVersion":"0.3.1","name":"test","plugins":null}`,
			`{"cniVersion":"0.3.1","name":"test"}`,
		} {
			_, err := LoadIPAMConfiguration([]byte(conf), "")
			Expect(err).To(HaveOccurred())
		}
	})
})
