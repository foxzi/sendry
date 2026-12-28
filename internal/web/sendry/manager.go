package sendry

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/foxzi/sendry/internal/web/config"
)

// Manager manages multiple Sendry server clients
type Manager struct {
	clients map[string]*Client
	servers []config.SendryServer
	mu      sync.RWMutex

	// Server addresses rarely change, so they are asked for once in
	// serverInfoTTL instead of on every page with server statuses
	infoMu sync.Mutex
	info   map[string]cachedServerInfo
	// infoFailed is when OutgoingIPs last got no answer from a server
	infoFailed map[string]time.Time
}

type cachedServerInfo struct {
	info *ServerInfoResponse
	at   time.Time
}

const serverInfoTTL = 10 * time.Minute

// How long OutgoingIPs waits for the servers, and for how long it does not
// ask again one that did not answer: pages must not hang on an offline MTA.
const (
	outgoingIPsTimeout = 3 * time.Second
	serverInfoRetry    = time.Minute
)

// NewManager creates a new Sendry manager
func NewManager(servers []config.SendryServer) *Manager {
	m := &Manager{
		clients: make(map[string]*Client),
		servers: servers,
		info:    make(map[string]cachedServerInfo),

		infoFailed: make(map[string]time.Time),
	}

	for _, s := range servers {
		m.clients[s.Name] = NewClient(s.BaseURL, s.APIKey)
	}

	return m
}

// GetClient returns a client by server name
func (m *Manager) GetClient(name string) (*Client, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	client, ok := m.clients[name]
	if !ok {
		return nil, fmt.Errorf("server %q not found", name)
	}
	return client, nil
}

// GetServers returns all configured servers
func (m *Manager) GetServers() []config.SendryServer {
	return m.servers
}

// GetServerByName returns a server config by name
func (m *Manager) GetServerByName(name string) (*config.SendryServer, error) {
	for i := range m.servers {
		if m.servers[i].Name == name {
			return &m.servers[i], nil
		}
	}
	return nil, fmt.Errorf("server %q not found", name)
}

// ServerStatus represents server status with health info
type ServerStatus struct {
	Name      string
	BaseURL   string
	Env       string
	Online    bool
	Version   string
	Uptime    string
	QueueSize int
	Error     string
	// Hostname and Addresses come from GET /api/v1/server; empty for an
	// offline server or an MTA version without that endpoint
	Hostname  string
	Addresses []ServerAddress
}

// ServerAddress is an outgoing IP address of a server. Public is false for
// a private address: the server is behind NAT and receivers see another one.
type ServerAddress struct {
	IP     string
	Public bool
	IPv4   bool
}

// PublicIPv4 is the address a DNSBL check is for, "" when there is none. A
// private one cannot be listed and the MTA checks only IPv4.
func PublicIPv4(addrs []ServerAddress) string {
	for _, a := range addrs {
		if a.IPv4 && a.Public {
			return a.IP
		}
	}
	return ""
}

// fillServerInfo adds the hostname and addresses of an online server,
// from the cache when it is fresh. A failed request keeps the last answer.
func (m *Manager) fillServerInfo(ctx context.Context, status *ServerStatus, client *Client) {
	info, _ := m.serverInfo(ctx, status.Name, client)
	if info == nil {
		return
	}
	status.Hostname = info.Hostname
	status.Addresses = serverAddresses(info)
}

// serverInfo returns the cached answer of a server while it is fresh, else
// asks again. On an error the last known answer is returned with it.
func (m *Manager) serverInfo(ctx context.Context, name string, client *Client) (*ServerInfoResponse, error) {
	m.infoMu.Lock()
	cached, ok := m.info[name]
	m.infoMu.Unlock()
	if ok && time.Since(cached.at) <= serverInfoTTL {
		return cached.info, nil
	}
	fresh, err := client.ServerInfo(ctx)
	if err != nil {
		return cached.info, err
	}
	m.infoMu.Lock()
	m.info[name] = cachedServerInfo{info: fresh, at: time.Now()}
	delete(m.infoFailed, name)
	m.infoMu.Unlock()
	return fresh, nil
}

func serverAddresses(info *ServerInfoResponse) []ServerAddress {
	var addrs []ServerAddress
	if info.IPv4 != "" {
		addrs = append(addrs, ServerAddress{IP: info.IPv4, Public: isPublicIP(info.IPv4), IPv4: true})
	}
	if info.IPv6 != "" {
		addrs = append(addrs, ServerAddress{IP: info.IPv6, Public: isPublicIP(info.IPv6)})
	}
	return addrs
}

// OutgoingIPs returns the public addresses the servers send from, in config
// order, and the names of the servers whose address is not known: offline
// ones, an MTA version that does not report it, a server behind NAT.
func (m *Manager) OutgoingIPs(ctx context.Context) (ips, unknown []string) {
	ctx, cancel := context.WithTimeout(ctx, outgoingIPsTimeout)
	defer cancel()

	infos := make([]*ServerInfoResponse, len(m.servers))
	var wg sync.WaitGroup
	for i, s := range m.servers {
		client, err := m.GetClient(s.Name)
		if err != nil {
			continue
		}
		m.infoMu.Lock()
		failed, known := m.infoFailed[s.Name], m.info[s.Name].info
		m.infoMu.Unlock()
		if time.Since(failed) < serverInfoRetry {
			infos[i] = known
			continue
		}
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			info, err := m.serverInfo(ctx, name, client)
			infos[i] = info
			if err != nil {
				m.infoMu.Lock()
				m.infoFailed[name] = time.Now()
				m.infoMu.Unlock()
			}
		}(i, s.Name)
	}
	wg.Wait()

	seen := make(map[string]bool)
	for i, s := range m.servers {
		found, nat := false, false
		if infos[i] != nil {
			for _, a := range serverAddresses(infos[i]) {
				if !a.Public {
					// Receivers see another IPv4; a local IPv6 is just not used.
					nat = nat || a.IPv4
					continue
				}
				found = true
				if !seen[a.IP] {
					seen[a.IP] = true
					ips = append(ips, a.IP)
				}
			}
		}
		if !found || nat {
			unknown = append(unknown, s.Name)
		}
	}
	return ips, unknown
}

func isPublicIP(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// GetAllStatus returns health status of all servers
func (m *Manager) GetAllStatus(ctx context.Context) []*ServerStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var wg sync.WaitGroup
	results := make([]*ServerStatus, len(m.servers))

	for i, s := range m.servers {
		wg.Add(1)
		go func(idx int, srv config.SendryServer) {
			defer wg.Done()

			status := &ServerStatus{
				Name:    srv.Name,
				BaseURL: srv.BaseURL,
				Env:     srv.Env,
			}

			client := m.clients[srv.Name]
			health, err := client.Health(ctx)
			if err != nil {
				status.Online = false
				status.Error = err.Error()
			} else {
				status.Online = health.Status == "ok"
				status.Version = health.Version
				status.Uptime = health.Uptime
				if health.Queue != nil {
					status.QueueSize = health.Queue.Waiting()
				}
				m.fillServerInfo(ctx, status, client)
			}

			results[idx] = status
		}(i, s)
	}

	wg.Wait()
	return results
}

// GetServerStatus returns status of a single server
func (m *Manager) GetServerStatus(ctx context.Context, name string) (*ServerStatus, error) {
	server, err := m.GetServerByName(name)
	if err != nil {
		return nil, err
	}

	client, err := m.GetClient(name)
	if err != nil {
		return nil, err
	}

	status := &ServerStatus{
		Name:    server.Name,
		BaseURL: server.BaseURL,
		Env:     server.Env,
	}

	health, err := client.Health(ctx)
	if err != nil {
		status.Online = false
		status.Error = err.Error()
	} else {
		status.Online = health.Status == "ok"
		status.Version = health.Version
		status.Uptime = health.Uptime
		if health.Queue != nil {
			status.QueueSize = health.Queue.Waiting()
		}
		m.fillServerInfo(ctx, status, client)
	}

	return status, nil
}
