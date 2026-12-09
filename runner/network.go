package runner

import (
	"net"
	"net/netip"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// LocalNetwork returns the first up, non-loopback interface with a private IP.
// It makes no outbound requests and does not inspect the host outside its namespace.
func LocalNetwork(natIP string) api.RunnerNetwork {
	n := api.RunnerNetwork{NATIP: natIP}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			prefix, err := netip.ParsePrefix(addr.String())
			if err != nil || !prefix.Addr().IsPrivate() {
				continue
			}
			n.PrivateIP = prefix.Addr().String()
			if mac := iface.HardwareAddr.String(); mac != "" {
				if _, err := net.ParseMAC(mac); err == nil {
					n.MACAddress = mac
				}
			}
			return n
		}
	}
	return n
}
