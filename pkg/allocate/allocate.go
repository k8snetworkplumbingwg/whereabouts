package allocate

import (
	"fmt"
	"net"

	"github.com/k8snetworkplumbingwg/whereabouts/pkg/iphelpers"
	"github.com/k8snetworkplumbingwg/whereabouts/pkg/logging"
	"github.com/k8snetworkplumbingwg/whereabouts/pkg/types"
)

// AssignmentError defines an IP assignment error.
type AssignmentError struct {
	firstIP       net.IP
	lastIP        net.IP
	ipnet         net.IPNet
	excludeRanges []string
}

func (a AssignmentError) Error() string {
	return fmt.Sprintf("Could not allocate IP in range: ip: %v / - %v / range: %s / excludeRanges: %v",
		a.firstIP, a.lastIP, a.ipnet.String(), a.excludeRanges)
}

// AssignIP assigns an IP using a range and a reserve list.
func AssignIP(ipamConf types.RangeConfiguration, reservelist []types.IPReservation, containerID, podRef, ifName string) (net.IPNet, []types.IPReservation, error) {
	return AssignIPForClaim(ipamConf, reservelist, containerID, podRef, ifName, "", nil)
}

// AssignIPForClaim assigns an IP for an optional IPAMClaim.
// When claimRef is set and preferredIPs is non-empty, those addresses are reused
// (idempotent take-over for VM stop/start and live migration). Otherwise a new
// address is chosen and tagged with claimRef when present.
func AssignIPForClaim(ipamConf types.RangeConfiguration, reservelist []types.IPReservation, containerID, podRef, ifName, claimRef string, preferredIPs []net.IP) (net.IPNet, []types.IPReservation, error) {
	_, ipnet, err := net.ParseCIDR(ipamConf.Range)
	if err != nil {
		return net.IPNet{}, nil, fmt.Errorf("invalid range CIDR %q: %w", ipamConf.Range, err)
	}

	// Legacy / same-pod idempotency: podRef + ifName already allocated.
	for i, r := range reservelist {
		if r.PodRef == podRef && r.IfName == ifName {
			logging.Debugf("IP already allocated for podRef: %q - ifName:%q - IP: %s", podRef, ifName, r.IP.String())
			if r.ContainerID != containerID {
				logging.Debugf("updating container ID: %q", containerID)
				reservelist[i].ContainerID = containerID
			}
			if claimRef != "" && reservelist[i].IPAMClaimRef == "" {
				reservelist[i].IPAMClaimRef = claimRef
			}
			return net.IPNet{IP: r.IP, Mask: ipnet.Mask}, reservelist, nil
		}
	}

	if claimRef != "" {
		// Existing claim-backed reservation (same interface): hand off to new pod.
		for i, r := range reservelist {
			if r.IPAMClaimRef == claimRef && r.IfName == ifName {
				logging.Debugf("Reusing claim-backed IP %s for claim %q (podRef %q -> %q)", r.IP, claimRef, r.PodRef, podRef)
				reservelist[i].ContainerID = containerID
				reservelist[i].PodRef = podRef
				reservelist[i].IfName = ifName
				return net.IPNet{IP: r.IP, Mask: ipnet.Mask}, reservelist, nil
			}
		}

		sawPreferred := false
		for _, pref := range preferredIPs {
			if pref == nil {
				continue
			}
			sawPreferred = true
			if !preferredIPUsable(ipamConf, *ipnet, pref) {
				logging.Debugf("Skipping preferred claim IP %s outside range or excluded for claim %q", pref, claimRef)
				continue
			}
			blocked := false
			for i, r := range reservelist {
				if !r.IP.Equal(pref) {
					continue
				}
				if !canTakeOverReservation(r, podRef, claimRef) {
					logging.Debugf("Preferred claim IP %s is held by pod %q claim %q; not taking it over for claim %q", pref, r.PodRef, r.IPAMClaimRef, claimRef)
					blocked = true
					break
				}
				logging.Debugf("Taking over preferred claim IP %s for claim %q", pref, claimRef)
				reservelist[i].ContainerID = containerID
				reservelist[i].PodRef = podRef
				reservelist[i].IfName = ifName
				reservelist[i].IPAMClaimRef = claimRef
				return net.IPNet{IP: r.IP, Mask: ipnet.Mask}, reservelist, nil
			}
			if blocked {
				continue
			}
			logging.Debugf("Reserving preferred claim IP %s for claim %q", pref, claimRef)
			reservelist = append(reservelist, types.IPReservation{
				IP:           pref,
				ContainerID:  containerID,
				PodRef:       podRef,
				IfName:       ifName,
				IPAMClaimRef: claimRef,
			})
			return net.IPNet{IP: pref, Mask: ipnet.Mask}, reservelist, nil
		}
		if sawPreferred {
			return net.IPNet{}, reservelist, fmt.Errorf("no usable preferred IP for claim %s", claimRef)
		}
	}

	newip, updatedreservelist, err := IterateForAssignment(*ipnet, ipamConf.RangeStart, ipamConf.RangeEnd, reservelist, ipamConf.OmitRanges, containerID, podRef, ifName)
	if err != nil {
		return net.IPNet{}, nil, err
	}
	if claimRef != "" {
		for i := range updatedreservelist {
			if updatedreservelist[i].IP.Equal(newip) && updatedreservelist[i].PodRef == podRef && updatedreservelist[i].IfName == ifName {
				updatedreservelist[i].IPAMClaimRef = claimRef
				break
			}
		}
	}
	return net.IPNet{IP: newip, Mask: ipnet.Mask}, updatedreservelist, nil
}

// DeallocateIP removes allocation from reserve list. Returns the updated reserve list and the deallocated IP.
func DeallocateIP(reservelist []types.IPReservation, containerID, ifName string) ([]types.IPReservation, net.IP) {
	index := getMatchingIPReservationIndex(reservelist, containerID, ifName)
	if index < 0 {
		// Allocation not found. Return the original reserve list and nil IP.
		return reservelist, nil
	}

	ip := reservelist[index].IP
	logging.Debugf("Deallocating given previously used IP: %v", ip.String())

	return removeIdxFromSlice(reservelist, index), ip
}

// preferredIPUsable reports whether pref lies in the configured range and is not excluded.
func preferredIPUsable(ipamConf types.RangeConfiguration, ipnet net.IPNet, pref net.IP) bool {
	if pref == nil || !ipnet.Contains(pref) {
		return false
	}
	if ipamConf.RangeStart != nil && iphelpers.CompareIPs(pref, ipamConf.RangeStart) < 0 {
		return false
	}
	if ipamConf.RangeEnd != nil && iphelpers.CompareIPs(pref, ipamConf.RangeEnd) > 0 {
		return false
	}
	for _, omit := range ipamConf.OmitRanges {
		subnet, err := parseExcludedRange(omit)
		if err != nil {
			continue
		}
		if subnet.Contains(pref) {
			return false
		}
	}
	return true
}

// canTakeOverReservation allows a claim to adopt an address only when this pod
// or this claim already owns it. Addresses held by another workload stay reserved.
func canTakeOverReservation(r types.IPReservation, podRef, claimRef string) bool {
	if r.IsAllocated {
		return false
	}
	if r.IPAMClaimRef != "" && r.IPAMClaimRef != claimRef {
		return false
	}
	if r.PodRef != "" && r.PodRef != podRef && r.IPAMClaimRef != claimRef {
		return false
	}
	return true
}

func getMatchingIPReservationIndex(reservelist []types.IPReservation, id, ifName string) int {
	for idx, v := range reservelist {
		if v.ContainerID == id && v.IfName == ifName {
			return idx
		}
	}
	return -1
}

func removeIdxFromSlice(s []types.IPReservation, i int) []types.IPReservation {
	s[i] = s[len(s)-1]
	return s[:len(s)-1]
}

// IterateForAssignment iterates given an IP/IPNet and a list of reserved IPs and exluded subnets.
// Valid IPs are contained within the ipnet, excluding the network and broadcast address.
// If rangeStart is specified, it is respected if it lies within the ipnet.
// If rangeEnd is specified, it is respected if it lies within the ipnet and if it is >= rangeStart.
// reserveList holds a list of reserved IPs.
// excludeRanges holds a list of subnets to be excluded (meaning the full subnet, including the network and broadcast IP).
func IterateForAssignment(ipnet net.IPNet, rangeStart net.IP, rangeEnd net.IP, reserveList []types.IPReservation, excludeRanges []string, containerID, podRef, ifName string) (net.IP, []types.IPReservation, error) {
	// Get the valid range, delimited by the ipnet's first and last usable IP as well as the rangeStart and rangeEnd.
	firstIP, lastIP, err := iphelpers.GetIPRange(ipnet, rangeStart, rangeEnd)
	if err != nil {
		logging.Errorf("GetIPRange request failed with: %v", err)
		return net.IP{}, reserveList, err
	}
	logging.Debugf("IterateForAssignment input >> range_start: %v | range_end: %v | ipnet: %v | first IP: %v | last IP: %v",
		rangeStart, rangeEnd, ipnet.String(), firstIP, lastIP)

	// Build reserved map.
	reserved := make(map[string]bool)
	for _, r := range reserveList {
		reserved[r.IP.String()] = true
	}

	// Build excluded list, "192.168.2.229/30", "192.168.1.229/30".
	excluded := []*net.IPNet{}
	for _, v := range excludeRanges {
		subnet, err := parseExcludedRange(v)
		if err != nil {
			return net.IP{}, reserveList, fmt.Errorf("could not parse exclude range, err: %q", err)
		}
		excluded = append(excluded, subnet)
	}

	// Iterate over every IP address in the range, accounting for reserved IPs and exclude ranges. Make sure that ip is
	// within ipnet, and make sure that ip is smaller than lastIP.
	for ip := firstIP; ipnet.Contains(ip) && iphelpers.CompareIPs(ip, lastIP) <= 0; ip = iphelpers.IncIP(ip) {
		// If already reserved, skip it.
		if reserved[ip.String()] {
			continue
		}
		// If this IP is within the range of one of the excluded subnets, jump to the exluded subnet's broadcast address
		// and skip.
		if skipTo := skipExcludedSubnets(ip, excluded); skipTo != nil {
			ip = skipTo
			continue
		}
		// Assign and reserve the IP and return.
		logging.Debugf("Reserving IP: %q - container ID %q - podRef: %q - ifName: %q", ip.String(), containerID, podRef, ifName)
		reserveList = append(reserveList, types.IPReservation{IP: ip, ContainerID: containerID, PodRef: podRef, IfName: ifName})
		return ip, reserveList, nil
	}

	// No IP address for assignment found, return an error.
	return net.IP{}, reserveList, AssignmentError{firstIP, lastIP, ipnet, excludeRanges}
}

// skipExcludedSubnets iterates through all subnets and checks if ip is part of them. If i is part of one of the subnets,
// return the subnet's broadcast address.
func skipExcludedSubnets(ip net.IP, excluded []*net.IPNet) net.IP {
	for _, subnet := range excluded {
		if subnet.Contains(ip) {
			broadcastIP := iphelpers.SubnetBroadcastIP(*subnet)
			logging.Debugf("excluding %v and moving to the end of the excluded range: %v", subnet, broadcastIP)
			return broadcastIP
		}
	}
	return nil
}

// parseExcludedRange parses a provided string to a net.IPNet.
// If the provided string is a valid CIDR, return the net.IPNet for that CIDR.
// If the provided string is a valid IP address, add the /32 or /128 prefix to form the CIDR and return the net.IPNet.
// Otherwise, return the error.
func parseExcludedRange(s string) (*net.IPNet, error) {
	// Try parsing CIDRs.
	_, subnet, err := net.ParseCIDR(s)
	if err == nil {
		return subnet, nil
	}
	// The user might have given a single IP address, try parsing that - if it does not parse, return the error that
	// we got earlier.
	ip := net.ParseIP(s)
	if ip == nil {
		return nil, err
	}
	// If the address parses, check if it's IPv4 or IPv6 and add the correct prefix.
	if ip.To4() != nil {
		_, subnet, err = net.ParseCIDR(fmt.Sprintf("%s/32", s))
	} else {
		_, subnet, err = net.ParseCIDR(fmt.Sprintf("%s/128", s))
	}
	return subnet, err
}
