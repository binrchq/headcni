package lease

import (
	"time"

	"binrc.com/headcni/pkg/ip"
)

// Lease represents a network lease
type Lease struct {
	Subnet     ip.IP4Net
	IPv6Subnet ip.IP6Net
	Attrs      *LeaseAttrs
	Expiration time.Time
}

// LeaseAttrs represents lease attributes
type LeaseAttrs struct {
	BackendType string
	BackendData map[string]string
}

// NewLease creates a new lease
func NewLease(subnet ip.IP4Net, attrs *LeaseAttrs) *Lease {
	return &Lease{
		Subnet: subnet,
		Attrs:  attrs,
	}
}

// NewLeaseWithIPv6 creates a new lease with IPv6 support
func NewLeaseWithIPv6(subnet ip.IP4Net, ipv6Subnet ip.IP6Net, attrs *LeaseAttrs) *Lease {
	return &Lease{
		Subnet:     subnet,
		IPv6Subnet: ipv6Subnet,
		Attrs:      attrs,
	}
}

// IsExpired returns true if the lease is expired
func (l *Lease) IsExpired() bool {
	return !l.Expiration.IsZero() && time.Now().After(l.Expiration)
}

// SetExpiration sets the lease expiration time
func (l *Lease) SetExpiration(duration time.Duration) {
	l.Expiration = time.Now().Add(duration)
}

// GetBackendType returns the backend type
func (l *Lease) GetBackendType() string {
	if l.Attrs == nil {
		return ""
	}
	return l.Attrs.BackendType
}

// GetBackendData returns the backend data
func (l *Lease) GetBackendData() map[string]string {
	if l.Attrs == nil {
		return make(map[string]string)
	}
	return l.Attrs.BackendData
}

// SetBackendData sets the backend data
func (l *Lease) SetBackendData(data map[string]string) {
	if l.Attrs == nil {
		l.Attrs = &LeaseAttrs{}
	}
	l.Attrs.BackendData = data
}

// HasIPv4 returns true if the lease has IPv4 subnet
func (l *Lease) HasIPv4() bool {
	return !l.Subnet.Empty()
}

// HasIPv6 returns true if the lease has IPv6 subnet
func (l *Lease) HasIPv6() bool {
	return !l.IPv6Subnet.Empty()
}

// String returns the string representation of the lease
func (l *Lease) String() string {
	if l.HasIPv4() && l.HasIPv6() {
		return l.Subnet.String() + " " + l.IPv6Subnet.String()
	} else if l.HasIPv4() {
		return l.Subnet.String()
	} else if l.HasIPv6() {
		return l.IPv6Subnet.String()
	}
	return "empty lease"
}
