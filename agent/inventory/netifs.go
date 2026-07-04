package inventory

import (
	"net"

	"github.com/eavalenzuela/Moebius/shared/models"
)

// readNetworkInterfaces lists up, non-loopback interfaces with their MAC and
// addresses. Platform-independent; used by all hardware collectors.
func readNetworkInterfaces() ([]models.NetworkIfInfo, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}

	var result []models.NetworkIfInfo
	for _, iface := range ifaces {
		// Skip loopback and down interfaces
		if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}

		ni := models.NetworkIfInfo{
			Name: iface.Name,
			MAC:  iface.HardwareAddr.String(),
		}

		addrs, err := iface.Addrs()
		if err == nil {
			for _, addr := range addrs {
				ni.IPs = append(ni.IPs, addr.String())
			}
		}

		result = append(result, ni)
	}

	return result, nil
}
