package middleware

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/tracking"
)

// RateLimiter provides in-memory rate limiting
type RateLimiter struct {
	mu       sync.RWMutex
	counters map[string]*rateLimitCounter
}

type rateLimitCounter struct {
	minuteCount int
	hourCount   int
	minuteReset time.Time
	hourReset   time.Time
}

// NewRateLimiter creates a new rate limiter
func NewRateLimiter() *RateLimiter {
	rl := &RateLimiter{
		counters: make(map[string]*rateLimitCounter),
	}
	// Start cleanup goroutine
	go rl.cleanup()
	return rl
}

// Allow checks if a request is allowed and increments counters
func (rl *RateLimiter) Allow(keyID string, limitMinute, limitHour int) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	counter, exists := rl.counters[keyID]
	if !exists {
		counter = &rateLimitCounter{
			minuteReset: now.Add(time.Minute),
			hourReset:   now.Add(time.Hour),
		}
		rl.counters[keyID] = counter
	}

	// Reset counters if window expired
	if now.After(counter.minuteReset) {
		counter.minuteCount = 0
		counter.minuteReset = now.Add(time.Minute)
	}
	if now.After(counter.hourReset) {
		counter.hourCount = 0
		counter.hourReset = now.Add(time.Hour)
	}

	// Check limits
	if limitMinute > 0 && counter.minuteCount >= limitMinute {
		return false
	}
	if limitHour > 0 && counter.hourCount >= limitHour {
		return false
	}

	// Increment counters
	counter.minuteCount++
	counter.hourCount++
	return true
}

// cleanup removes expired counters periodically
func (rl *RateLimiter) cleanup() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		rl.mu.Lock()
		now := time.Now()
		for key, counter := range rl.counters {
			// Remove if both windows have expired
			if now.After(counter.minuteReset) && now.After(counter.hourReset) {
				delete(rl.counters, key)
			}
		}
		rl.mu.Unlock()
	}
}

// Global rate limiter instance
var globalRateLimiter = NewRateLimiter()

type ctxKey string

const ctxKeyAPIKey ctxKey = "api_key"
const ctxKeyUserEmail ctxKey = "user_email"
const ctxKeyUserID ctxKey = "user_id"
const ctxKeyUserRole ctxKey = "user_role"

// WithUser returns ctx carrying the authenticated user, as Auth sets it.
func WithUser(ctx context.Context, id, email, role string) context.Context {
	ctx = context.WithValue(ctx, ctxKeyUserEmail, email)
	ctx = context.WithValue(ctx, ctxKeyUserID, id)
	return context.WithValue(ctx, ctxKeyUserRole, role)
}

// GetUserEmail returns the authenticated user's email from request context
func GetUserEmail(r *http.Request) string {
	if email, ok := r.Context().Value(ctxKeyUserEmail).(string); ok {
		return email
	}
	return ""
}

// GetUserID returns the authenticated user's ID from request context
func GetUserID(r *http.Request) string {
	if id, ok := r.Context().Value(ctxKeyUserID).(string); ok {
		return id
	}
	return ""
}

// GetUserRole returns the authenticated user's role from request context
func GetUserRole(r *http.Request) string {
	if role, ok := r.Context().Value(ctxKeyUserRole).(string); ok {
		return role
	}
	return ""
}

// IsAdmin returns true if the authenticated user has admin role
func IsAdmin(r *http.Request) bool {
	return GetUserRole(r) == "admin"
}

// Logger middleware logs HTTP requests
func Logger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()

			// Wrap response writer to capture status code
			wrapped := &responseWriter{ResponseWriter: w, status: http.StatusOK}

			next.ServeHTTP(wrapped, r)

			logger.Info("http request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", wrapped.status,
				"duration", time.Since(start),
				"ip", r.RemoteAddr,
			)
		})
	}
}

// Recovery middleware recovers from panics
func Recovery(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if err := recover(); err != nil {
					logger.Error("panic recovered",
						"error", err,
						"stack", string(debug.Stack()),
					)
					http.Error(w, "Internal Server Error", http.StatusInternalServerError)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// Auth middleware requires a valid, unexpired session (the "session" cookie
// checked against the sessions table) and redirects to /auth/login otherwise.
func Auth(cfg *config.Config, database *db.DB, logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Get session cookie
			cookie, err := r.Cookie("session")
			if err != nil {
				// No session, redirect to login
				http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
				return
			}

			// Validate session and get user info
			var userID, email, role string
			err = database.QueryRow(
				"SELECT s.user_id, u.email, COALESCE(u.role, 'user') FROM sessions s JOIN users u ON s.user_id = u.id WHERE s.id = ? AND s.expires_at > ?",
				cookie.Value, time.Now(),
			).Scan(&userID, &email, &role)

			if err != nil {
				// Invalid session, redirect to login
				http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
				return
			}

			// Session valid, add user info to context
			ctx := context.WithValue(r.Context(), ctxKeyUserEmail, email)
			ctx = context.WithValue(ctx, ctxKeyUserID, userID)
			ctx = context.WithValue(ctx, ctxKeyUserRole, role)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// AdminOnly restricts access to admin users only; forbidden answers everyone
// else (the panel renders its error page there).
func AdminOnly(forbidden http.HandlerFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !IsAdmin(r) {
				forbidden(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// SameOrigin rejects state-changing requests sent from another site (CSRF).
// The session cookie is SameSite=Lax, which does not cover sibling subdomains
// of the same site, so the browser's Sec-Fetch-Site is checked: only
// same-origin and user-initiated ("none") requests pass. Browsers without
// Sec-Fetch-Site are checked by Origin against Host. Requests with neither
// header do not come from a browser form or fetch and are let through.
func SameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if !isSameOriginRequest(r) {
			http.Error(w, "Cross-site request rejected", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isSameOriginRequest(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin" || site == "none"
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

// SecurityHeaders sets headers every panel response should carry: the panel
// must not be framed by other sites (clickjacking) and the browser must not
// guess content types. Handlers may still set stricter values themselves.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// Uploads serves user-uploaded media. Files are shown inline (they are images
// embedded in emails), but an SVG may carry scripts: a sandbox CSP keeps it
// from running on the panel origin when opened directly. Directory listings
// are not served, so the uploaded files cannot be enumerated.
func Uploads(dir string) http.Handler {
	fs := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'")
		fs.ServeHTTP(w, r)
	})
}

// IsPublicTrackingPath reports whether path is a public open/click/unsubscribe
// endpoint (/t/..., /u/...), reachable by anyone who has a mail.
func IsPublicTrackingPath(path string) bool {
	return strings.HasPrefix(path, "/t/") || strings.HasPrefix(path, "/u/")
}

// MethodOverride middleware allows overriding HTTP method via _method form field.
// Public tracking paths are skipped: parsing the form here would read an
// unbounded body before the handler can limit it.
func MethodOverride(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !IsPublicTrackingPath(r.URL.Path) {
			method := r.FormValue("_method")
			if method != "" {
				r.Method = method
			}
		}
		next.ServeHTTP(w, r)
	})
}

// responseWriter wraps http.ResponseWriter to capture status code
type responseWriter struct {
	http.ResponseWriter
	status int
}

func (w *responseWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// APIAuth middleware authenticates API requests using API keys
func APIAuth(apiKeys *repository.APIKeyRepository, logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Get API key from header
			auth := r.Header.Get("Authorization")
			if auth == "" {
				auth = r.Header.Get("X-API-Key")
			}

			// Strip Bearer prefix if present
			auth = strings.TrimPrefix(auth, "Bearer ")

			if auth == "" {
				sendAPIError(w, http.StatusUnauthorized, "API key required")
				return
			}

			// Hash and lookup
			keyHash := repository.HashKey(auth)
			apiKey, err := apiKeys.GetByHash(keyHash)
			if err != nil {
				logger.Error("API key lookup failed", "error", err)
				sendAPIError(w, http.StatusInternalServerError, "Authentication failed")
				return
			}

			if apiKey == nil {
				sendAPIError(w, http.StatusUnauthorized, "Invalid API key")
				return
			}

			if !apiKey.Active {
				sendAPIError(w, http.StatusUnauthorized, "API key is inactive")
				return
			}

			// Check expiration
			if apiKey.ExpiresAt != nil && time.Now().After(*apiKey.ExpiresAt) {
				sendAPIError(w, http.StatusUnauthorized, "API key expired")
				return
			}

			// Check rate limits
			if apiKey.RateLimitMinute > 0 || apiKey.RateLimitHour > 0 {
				if !globalRateLimiter.Allow(apiKey.ID, apiKey.RateLimitMinute, apiKey.RateLimitHour) {
					sendAPIError(w, http.StatusTooManyRequests, "Rate limit exceeded")
					return
				}
			}

			// Update last used (async to not slow down request)
			go func() {
				if err := apiKeys.UpdateLastUsed(apiKey.ID); err != nil {
					logger.Warn("failed to update API key last used", "error", err)
				}
			}()

			// Add to context
			ctx := context.WithValue(r.Context(), ctxKeyAPIKey, apiKey)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireAPIPermission lets the request through only when the API key set by
// APIAuth holds the permission; otherwise it answers 403.
func RequireAPIPermission(perm string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := GetAPIKeyFromContext(r)
		if key == nil || !key.HasPermission(perm) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]string{
				"error": "API key does not have the \"" + perm + "\" permission",
				"code":  "PERMISSION_DENIED",
			})
			return
		}
		next(w, r)
	}
}

// GetAPIKeyFromContext returns the API key from request context
func GetAPIKeyFromContext(r *http.Request) *models.APIKey {
	if key, ok := r.Context().Value(ctxKeyAPIKey).(*models.APIKey); ok {
		return key
	}
	return nil
}

// sendAPIError sends a JSON error response
func sendAPIError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// IPFilter middleware restricts access to allowed IPs. The client IP is taken
// from X-Real-IP / X-Forwarded-For only when the direct peer is one of the
// trusted proxies (server.trusted_proxies); otherwise the peer address is used,
// so the filter cannot be bypassed by forging these headers.
func IPFilter(allowedIPs []string, proxies tracking.TrustedProxies, logger *slog.Logger) func(http.Handler) http.Handler {
	// Parse allowed IPs/CIDRs
	var allowedNets []*net.IPNet
	var allowedAddrs []net.IP

	for _, ip := range allowedIPs {
		if strings.Contains(ip, "/") {
			_, ipNet, err := net.ParseCIDR(ip)
			if err != nil {
				logger.Warn("invalid CIDR in allowed_ips", "cidr", ip, "error", err)
				continue
			}
			allowedNets = append(allowedNets, ipNet)
		} else {
			parsed := net.ParseIP(ip)
			if parsed == nil {
				logger.Warn("invalid IP in allowed_ips", "ip", ip)
				continue
			}
			allowedAddrs = append(allowedAddrs, parsed)
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// If no IPs configured, allow all
			if len(allowedNets) == 0 && len(allowedAddrs) == 0 {
				next.ServeHTTP(w, r)
				return
			}

			clientIP := proxies.ClientIP(r)
			ip := net.ParseIP(clientIP)
			if ip == nil {
				logger.Warn("could not parse client IP", "ip", clientIP)
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}

			// Check against allowed addresses
			for _, allowed := range allowedAddrs {
				if allowed.Equal(ip) {
					next.ServeHTTP(w, r)
					return
				}
			}

			// Check against allowed networks
			for _, ipNet := range allowedNets {
				if ipNet.Contains(ip) {
					next.ServeHTTP(w, r)
					return
				}
			}

			logger.Warn("access denied by IP filter", "ip", clientIP, "path", r.URL.Path)
			http.Error(w, "Forbidden", http.StatusForbidden)
		})
	}
}
