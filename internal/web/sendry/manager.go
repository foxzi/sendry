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
}

type cachedServerInfo struct {
	info *ServerInfoResponse
	at   time.Time
}

const serverInfoTTL = 10 * time.Minute

// NewManager creates a new Sendry manager
func NewManager(servers []config.SendryServer) *Manager {
	m := &Manager{
		clients: make(map[string]*Client),
		servers: servers,
		info:    make(map[string]cachedServerInfo),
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

// fillServerInfo adds the hostname and addresses of an online server,
// from the cache when it is fresh. A failed request keeps the last answer.
func (m *Manager) fillServerInfo(ctx context.Context, status *ServerStatus, client *Client) {
	m.infoMu.Lock()
	cached, ok := m.info[status.Name]
	m.infoMu.Unlock()

	info := cached.info
	if !ok || time.Since(cached.at) > serverInfoTTL {
		if fresh, err := client.ServerInfo(ctx); err == nil {
			info = fresh
			m.infoMu.Lock()
			m.info[status.Name] = cachedServerInfo{info: fresh, at: time.Now()}
			m.infoMu.Unlock()
		}
	}
	if info == nil {
		return
	}
	status.Hostname = info.Hostname
	if info.IPv4 != "" {
		status.Addresses = append(status.Addresses, ServerAddress{IP: info.IPv4, Public: isPublicIP(info.IPv4), IPv4: true})
	}
	if info.IPv6 != "" {
		status.Addresses = append(status.Addresses, ServerAddress{IP: info.IPv6, Public: isPublicIP(info.IPv6)})
	}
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
					status.QueueSize = health.Queue.Pending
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
			status.QueueSize = health.Queue.Pending
		}
		m.fillServerInfo(ctx, status, client)
	}

	return status, nil
}
