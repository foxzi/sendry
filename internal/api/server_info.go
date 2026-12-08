package api

import (
	"net"
	"net/http"
)

// ServerInfoResponse is the response of GET /api/v1/server
type ServerInfoResponse struct {
	Hostname string `json:"hostname"`
	// IPv4 and IPv6 are the source addresses the OS picks for outgoing
	// connections, that is the addresses receivers see mail coming from.
	// Empty when the host has no route for the family. Behind NAT they are
	// private addresses.
	IPv4 string `json:"ipv4,omitempty"`
	IPv6 string `json:"ipv6,omitempty"`
}

// Public addresses used only to ask the kernel for a route: dialing UDP
// sends no packets, it just picks the source address.
const (
	routeProbeIPv4 = "8.8.8.8:53"
	routeProbeIPv6 = "[2001:4860:4860::8888]:53"
)

// outboundIP is replaced in tests.
var outboundIP = func(network, probe string) string {
	conn, err := net.Dial(network, probe)
	if err != nil {
		return ""
	}
	defer conn.Close()
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || addr.IP == nil {
		return ""
	}
	return addr.IP.String()
}

// handleServerInfo handles GET /api/v1/server
func (s *Server) handleServerInfo(w http.ResponseWriter, r *http.Request) {
	resp := ServerInfoResponse{
		IPv4: outboundIP("udp4", routeProbeIPv4),
		IPv6: outboundIP("udp6", routeProbeIPv6),
	}
	if s.fullConfig != nil {
		resp.Hostname = s.fullConfig.Server.Hostname
	}
	s.sendJSON(w, http.StatusOK, resp)
}
