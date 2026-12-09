package api

import (
	"errors"
	"net"
	"net/netip"
)

// RunnerNetwork is informational, self-reported metadata in a signed claim.
// PrivateIP and MACAddress describe the same interface in the runner namespace.
type RunnerNetwork struct {
	PrivateIP  string `json:"privateIP,omitempty"`
	MACAddress string `json:"macAddress,omitempty"`
	NATIP      string `json:"natIP,omitempty"`
}

func (n RunnerNetwork) Validate() error {
	if n.PrivateIP != "" {
		ip, err := netip.ParseAddr(n.PrivateIP)
		if err != nil || !ip.IsPrivate() || ip.Zone() != "" {
			return errors.New("invalid runner private IP")
		}
	}
	if n.MACAddress != "" {
		if _, err := net.ParseMAC(n.MACAddress); err != nil {
			return errors.New("invalid runner MAC address")
		}
	}
	if n.NATIP != "" {
		ip, err := netip.ParseAddr(n.NATIP)
		if err != nil || !ip.IsGlobalUnicast() || ip.Zone() != "" {
			return errors.New("invalid runner NAT IP")
		}
	}
	return nil
}
