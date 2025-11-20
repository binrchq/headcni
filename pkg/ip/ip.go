package ip

import (
	"fmt"
	"net"
	"strings"
)

// IP4 represents an IPv4 address
type IP4 [4]byte

// IP6 represents an IPv6 address
type IP6 [16]byte

// IP4Net represents an IPv4 network
type IP4Net struct {
	IP        IP4
	PrefixLen int
}

// IP6Net represents an IPv6 network
type IP6Net struct {
	IP        IP6
	PrefixLen int
}

// String returns the string representation of IP4
func (ip IP4) String() string {
	return fmt.Sprintf("%d.%d.%d.%d", ip[0], ip[1], ip[2], ip[3])
}

// String returns the string representation of IP6
func (ip IP6) String() string {
	return net.IP(ip[:]).String()
}

// String returns the string representation of IP4Net
func (ipn IP4Net) String() string {
	return fmt.Sprintf("%s/%d", ipn.IP.String(), ipn.PrefixLen)
}

// String returns the string representation of IP6Net
func (ipn IP6Net) String() string {
	return fmt.Sprintf("%s/%d", ipn.IP.String(), ipn.PrefixLen)
}

// Empty returns true if the IP4Net is empty
func (ipn IP4Net) Empty() bool {
	return ipn.IP == IP4{} && ipn.PrefixLen == 0
}

// Empty returns true if the IP6Net is empty
func (ipn IP6Net) Empty() bool {
	return ipn.IP == IP6{} && ipn.PrefixLen == 0
}

// Equal returns true if two IP4Net are equal
func (ipn IP4Net) Equal(other IP4Net) bool {
	return ipn.IP == other.IP && ipn.PrefixLen == other.PrefixLen
}

// Equal returns true if two IP6Net are equal
func (ipn IP6Net) Equal(other IP6Net) bool {
	return ipn.IP == other.IP && ipn.PrefixLen == other.PrefixLen
}

// ParseIP4Net parses an IPv4 network string
func ParseIP4Net(s string) (IP4Net, error) {
	ip, ipNet, err := net.ParseCIDR(s)
	if err != nil {
		return IP4Net{}, err
	}

	ipv4 := ip.To4()
	if ipv4 == nil {
		return IP4Net{}, fmt.Errorf("not an IPv4 address")
	}

	prefixLen, _ := ipNet.Mask.Size()

	var ip4 IP4
	copy(ip4[:], ipv4)

	return IP4Net{
		IP:        ip4,
		PrefixLen: prefixLen,
	}, nil
}

// ParseIP6Net parses an IPv6 network string
func ParseIP6Net(s string) (IP6Net, error) {
	ip, ipNet, err := net.ParseCIDR(s)
	if err != nil {
		return IP6Net{}, err
	}

	ipv6 := ip.To16()
	if ipv6 == nil {
		return IP6Net{}, fmt.Errorf("not an IPv6 address")
	}

	prefixLen, _ := ipNet.Mask.Size()

	var ip6 IP6
	copy(ip6[:], ipv6)

	return IP6Net{
		IP:        ip6,
		PrefixLen: prefixLen,
	}, nil
}

// ParseIP4 parses an IPv4 address string
func ParseIP4(s string) (IP4, error) {
	ip := net.ParseIP(s)
	if ip == nil {
		return IP4{}, fmt.Errorf("invalid IP address: %s", s)
	}

	ipv4 := ip.To4()
	if ipv4 == nil {
		return IP4{}, fmt.Errorf("not an IPv4 address: %s", s)
	}

	var ip4 IP4
	copy(ip4[:], ipv4)
	return ip4, nil
}

// ParseIP6 parses an IPv6 address string
func ParseIP6(s string) (IP6, error) {
	ip := net.ParseIP(s)
	if ip == nil {
		return IP6{}, fmt.Errorf("invalid IP address: %s", s)
	}

	ipv6 := ip.To16()
	if ipv6 == nil {
		return IP6{}, fmt.Errorf("not an IPv6 address: %s", s)
	}

	var ip6 IP6
	copy(ip6[:], ipv6)
	return ip6, nil
}

// FromIP4 converts net.IP to IP4
func FromIP4(ip net.IP) IP4 {
	var ip4 IP4
	ipv4 := ip.To4()
	if ipv4 != nil {
		copy(ip4[:], ipv4)
	}
	return ip4
}

// FromIP6 converts net.IP to IP6
func FromIP6(ip net.IP) IP6 {
	var ip6 IP6
	ipv6 := ip.To16()
	if ipv6 != nil {
		copy(ip6[:], ipv6)
	}
	return ip6
}

// ToIP converts IP4 to net.IP
func (ip IP4) ToIP() net.IP {
	return net.IP(ip[:])
}

// ToIP converts IP6 to net.IP
func (ip IP6) ToIP() net.IP {
	return net.IP(ip[:])
}

// Contains returns true if the IP4Net contains the given IP4
func (ipn IP4Net) Contains(ip IP4) bool {
	ipNet := &net.IPNet{
		IP:   ipn.IP.ToIP(),
		Mask: net.CIDRMask(ipn.PrefixLen, 32),
	}
	return ipNet.Contains(ip.ToIP())
}

// Contains returns true if the IP6Net contains the given IP6
func (ipn IP6Net) Contains(ip IP6) bool {
	ipNet := &net.IPNet{
		IP:   ipn.IP.ToIP(),
		Mask: net.CIDRMask(ipn.PrefixLen, 128),
	}
	return ipNet.Contains(ip.ToIP())
}

// Network returns the network address of the IP4Net
func (ipn IP4Net) Network() IP4 {
	ipNet := &net.IPNet{
		IP:   ipn.IP.ToIP(),
		Mask: net.CIDRMask(ipn.PrefixLen, 32),
	}
	return FromIP4(ipNet.IP)
}

// Network returns the network address of the IP6Net
func (ipn IP6Net) Network() IP6 {
	ipNet := &net.IPNet{
		IP:   ipn.IP.ToIP(),
		Mask: net.CIDRMask(ipn.PrefixLen, 128),
	}
	return FromIP6(ipNet.IP)
}

// Broadcast returns the broadcast address of the IP4Net
func (ipn IP4Net) Broadcast() IP4 {
	ipNet := &net.IPNet{
		IP:   ipn.IP.ToIP(),
		Mask: net.CIDRMask(ipn.PrefixLen, 32),
	}

	// Calculate broadcast address
	ip := ipNet.IP.To4()
	mask := ipNet.Mask

	var broadcast [4]byte
	for i := 0; i < 4; i++ {
		broadcast[i] = ip[i] | (^mask[i])
	}

	return IP4(broadcast)
}

// IsPrivate returns true if the IP4 is private
func (ip IP4) IsPrivate() bool {
	ipStr := ip.String()
	return strings.HasPrefix(ipStr, "10.") ||
		strings.HasPrefix(ipStr, "172.") ||
		strings.HasPrefix(ipStr, "192.168.")
}

// IsPrivate returns true if the IP6 is private
func (ip IP6) IsPrivate() bool {
	ipStr := ip.String()
	return strings.HasPrefix(ipStr, "fc00:") ||
		strings.HasPrefix(ipStr, "fd00:")
}

// IsLoopback returns true if the IP4 is loopback
func (ip IP4) IsLoopback() bool {
	return ip[0] == 127
}

// IsLoopback returns true if the IP6 is loopback
func (ip IP6) IsLoopback() bool {
	return ip == IP6{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}
}

// IsMulticast returns true if the IP4 is multicast
func (ip IP4) IsMulticast() bool {
	return ip[0] >= 224 && ip[0] <= 239
}

// IsMulticast returns true if the IP6 is multicast
func (ip IP6) IsMulticast() bool {
	return ip[0] == 0xff
}
