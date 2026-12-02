package allocate

import (
	"net"

	. "github.com/onsi/ginkgo"
	. "github.com/onsi/gomega"

	"github.com/k8snetworkplumbingwg/whereabouts/pkg/types"
)

var _ = Describe("AssignIPForClaim", func() {
	var (
		ipRange types.RangeConfiguration
	)

	BeforeEach(func() {
		ipRange = types.RangeConfiguration{
			Range:      "192.168.1.0/24",
			RangeStart: net.ParseIP("192.168.1.1"),
			RangeEnd:   net.ParseIP("192.168.1.10"),
		}
	})

	It("reuses a preferred claim IP for a new pod", func() {
		existing := []types.IPReservation{{
			IP:           net.ParseIP("192.168.1.5"),
			ContainerID:  "old-container",
			PodRef:       "ns/old-pod",
			IfName:       "net1",
			IPAMClaimRef: "ns/vm-net1",
		}}
		assigned, updated, err := AssignIPForClaim(
			ipRange, existing, "new-container", "ns/new-pod", "net1", "ns/vm-net1",
			[]net.IP{net.ParseIP("192.168.1.5")},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(assigned.IP.String()).To(Equal("192.168.1.5"))
		Expect(updated).To(HaveLen(1))
		Expect(updated[0].PodRef).To(Equal("ns/new-pod"))
		Expect(updated[0].ContainerID).To(Equal("new-container"))
		Expect(updated[0].IPAMClaimRef).To(Equal("ns/vm-net1"))
	})

	It("reserves a preferred IP that is not already allocated", func() {
		assigned, updated, err := AssignIPForClaim(
			ipRange, nil, "c1", "ns/pod", "net1", "ns/claim-a",
			[]net.IP{net.ParseIP("192.168.1.5")},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(assigned.IP.String()).To(Equal("192.168.1.5"))
		Expect(updated).To(HaveLen(1))
		Expect(updated[0].IPAMClaimRef).To(Equal("ns/claim-a"))
		Expect(updated[0].PodRef).To(Equal("ns/pod"))
	})

	It("does not take over a preferred IP owned by another pod", func() {
		existing := []types.IPReservation{{
			IP:          net.ParseIP("192.168.1.5"),
			ContainerID: "other-container",
			PodRef:      "ns/other-pod",
			IfName:      "net1",
		}}
		_, updated, err := AssignIPForClaim(
			ipRange, existing, "c1", "ns/pod", "net1", "ns/claim-a",
			[]net.IP{net.ParseIP("192.168.1.5")},
		)
		Expect(err).To(HaveOccurred())
		Expect(updated).To(Equal(existing))
	})

	It("does not take over a preferred IP owned by another claim", func() {
		existing := []types.IPReservation{{
			IP:           net.ParseIP("192.168.1.5"),
			ContainerID:  "other-container",
			PodRef:       "ns/other-pod",
			IfName:       "net2",
			IPAMClaimRef: "ns/other-claim",
		}}
		_, updated, err := AssignIPForClaim(
			ipRange, existing, "c1", "ns/pod", "net1", "ns/claim-a",
			[]net.IP{net.ParseIP("192.168.1.5")},
		)
		Expect(err).To(HaveOccurred())
		Expect(updated[0].IPAMClaimRef).To(Equal("ns/other-claim"))
		Expect(updated[0].PodRef).To(Equal("ns/other-pod"))
	})

	It("rejects a preferred IP outside the configured range", func() {
		_, updated, err := AssignIPForClaim(
			ipRange, nil, "c1", "ns/pod", "net1", "ns/claim-a",
			[]net.IP{net.ParseIP("192.168.1.50")},
		)
		Expect(err).To(HaveOccurred())
		Expect(updated).To(BeEmpty())
	})

	It("rejects a preferred IP in an exclude range", func() {
		ipRange.OmitRanges = []string{"192.168.1.5/32"}
		_, updated, err := AssignIPForClaim(
			ipRange, nil, "c1", "ns/pod", "net1", "ns/claim-a",
			[]net.IP{net.ParseIP("192.168.1.5")},
		)
		Expect(err).To(HaveOccurred())
		Expect(updated).To(BeEmpty())
	})

	It("allocates a fresh IP and tags it with the claim ref", func() {
		assigned, updated, err := AssignIPForClaim(
			ipRange, nil, "c1", "ns/pod", "net1", "ns/claim-a", nil,
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(assigned.IP.String()).To(Equal("192.168.1.1"))
		Expect(updated).To(HaveLen(1))
		Expect(updated[0].IPAMClaimRef).To(Equal("ns/claim-a"))
	})

	It("falls back to legacy AssignIP behavior without a claim", func() {
		assigned, updated, err := AssignIP(ipRange, nil, "c1", "ns/pod", "net1")
		Expect(err).NotTo(HaveOccurred())
		Expect(assigned.IP.String()).To(Equal("192.168.1.1"))
		Expect(updated[0].IPAMClaimRef).To(BeEmpty())
	})
})
