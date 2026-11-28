package ui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/karyadgtl/crossmouse/internal/topology"
)

const (
	TokenHeader = "X-CrossMouse-Token"
	TokenCookie = "crossmouse_ui"
	maxBodySize = 1 << 20
)

type Server struct {
	backend   Backend
	version   string
	token     string
	tokenHash [sha256.Size]byte
	template  *template.Template
	static    http.Handler
	handler   http.Handler
}

func New(backend Backend, version string) (*Server, error) {
	if backend == nil {
		return nil, fmt.Errorf("dashboard backend is required")
	}
	token, err := randomToken()
	if err != nil {
		return nil, err
	}
	static, err := embeddedStatic()
	if err != nil {
		return nil, err
	}
	tmpl, err := template.New("index").Parse(indexHTML)
	if err != nil {
		return nil, err
	}
	if version == "" {
		version = "dev"
	}
	s := &Server{
		backend:   backend,
		version:   version,
		token:     token,
		tokenHash: sha256.Sum256([]byte(token)),
		template:  tmpl,
		static:    http.StripPrefix("/static/", http.FileServer(http.FS(static))),
	}
	s.handler = s.guard(s.routes())
	return s, nil
}

func (s *Server) Handler() http.Handler { return s.handler }

func Listen(port int) (net.Listener, error) {
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("invalid dashboard port %d", port)
	}
	return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	select {
	case err := <-done:
		return ignoreClosed(err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		return ignoreClosed(<-done)
	}
}

func ignoreClosed(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.index)
	mux.Handle("/static/", s.static)
	mux.Handle("/api/", s.requireToken(http.HandlerFunc(s.api)))
	return mux
}

func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Scheme != "http" || !strings.EqualFold(u.Host, r.Host) || !loopbackHost(u.Host) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func loopbackHost(hostport string) bool {
	if hostport == "" {
		return false
	}
	host := hostport
	if parsed, _, err := net.SplitHostPort(hostport); err == nil {
		host = parsed
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) requireToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.Header.Get(TokenHeader)))
		if subtle.ConstantTimeCompare(sum[:], s.tokenHash[:]) != 1 {
			writeError(w, http.StatusUnauthorized, "invalid session token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     TokenCookie,
		Value:    s.token,
		Path:     "/",
		SameSite: http.SameSiteStrictMode,
	})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.template.ExecuteTemplate(w, "index", struct{ Version string }{Version: s.version}); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.URL.Path {
	case "/api/status":
		if !requireMethod(w, r, http.MethodGet) {
			return
		}
		writeJSON(w, http.StatusOK, s.backend.Status())
	case "/api/config":
		switch r.Method {
		case http.MethodGet:
			cfg, err := s.backend.Config()
			if err != nil {
				writeBackendError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, configView(cfg))
		case http.MethodPost:
			data, err := readBody(w, r)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			if err := s.backend.SetConfig(data); err != nil {
				writeBackendError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"saved": true, "restart_required": true})
		default:
			methodNotAllowed(w, http.MethodGet, http.MethodPost)
		}
	case "/api/connection":
		if !requireMethod(w, r, http.MethodPost) {
			return
		}
		s.connection(w, r)
	case "/api/debug":
		if !requireMethod(w, r, http.MethodPost) {
			return
		}
		s.debug(w, r)
	case "/api/secret":
		if !requireMethod(w, r, http.MethodGet) {
			return
		}
		s.secret(w, r)
	case "/api/topology":
		switch r.Method {
		case http.MethodGet:
			cfg, err := s.backend.Config()
			if err != nil {
				writeBackendError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, cfg.Layout())
		case http.MethodPut, http.MethodPost:
			s.saveTopology(w, r)
		default:
			methodNotAllowed(w, http.MethodGet, http.MethodPut)
		}
	case "/api/peers":
		if !requireMethod(w, r, http.MethodGet) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"peers": s.backend.Peers()})
	case "/api/log":
		if !requireMethod(w, r, http.MethodGet) {
			return
		}
		limit := 100
		if raw := r.URL.Query().Get("limit"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > 1000 {
				writeError(w, http.StatusBadRequest, "limit must be between 1 and 1000")
				return
			}
			limit = n
		}
		writeJSON(w, http.StatusOK, map[string]any{"lines": s.backend.Log(limit)})
	case "/api/handoff":
		if !requireMethod(w, r, http.MethodPost) {
			return
		}
		data, err := readBody(w, r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		var request struct {
			DeviceID string `json:"device_id"`
		}
		if err := decodeStrict(data, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid handoff request: "+err.Error())
			return
		}
		if strings.TrimSpace(request.DeviceID) == "" {
			writeError(w, http.StatusBadRequest, "device_id is required")
			return
		}
		if err := s.backend.Handoff(r.Context(), request.DeviceID); err != nil {
			writeBackendError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"started": true})
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) connection(w http.ResponseWriter, r *http.Request) {
	data, err := readBody(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var request struct {
		Action string `json:"action"`
		Role   string `json:"role,omitempty"`
	}
	if err := decodeStrict(data, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid connection request: "+err.Error())
		return
	}
	action := strings.ToLower(strings.TrimSpace(request.Action))
	role := strings.ToLower(strings.TrimSpace(request.Role))
	switch action {
	case "connect":
		if role != RoleListener && role != RoleController {
			writeError(w, http.StatusBadRequest, "role must be listener or controller")
			return
		}
	case "disconnect":
	default:
		writeError(w, http.StatusBadRequest, "action must be connect or disconnect")
		return
	}
	controller, ok := s.backend.(ConnectionController)
	if !ok {
		writeError(w, http.StatusNotImplemented, "connect/disconnect needs app.go integration")
		return
	}
	if action == "connect" {
		err = controller.Connect(r.Context(), role)
	} else {
		err = controller.Disconnect(r.Context())
	}
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"action": action, "role": role, "connected": action == "connect"})
}

func (s *Server) debug(w http.ResponseWriter, r *http.Request) {
	data, err := readBody(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeStrict(data, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid debug request: "+err.Error())
		return
	}
	if request.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	enabled := *request.Enabled
	if controller, ok := s.backend.(DebugController); ok {
		if err := controller.SetDebug(r.Context(), enabled); err != nil {
			writeBackendError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled, "restart_required": false})
		return
	}
	cfg, err := s.backend.Config()
	if err != nil {
		writeBackendError(w, err)
		return
	}
	next := *cfg
	next.Debug = enabled
	payload, err := json.Marshal(&next)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.backend.SetConfig(payload); err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled, "restart_required": true})
}

func (s *Server) secret(w http.ResponseWriter, r *http.Request) {
	provider, ok := s.backend.(SecretProvider)
	if !ok {
		writeError(w, http.StatusNotImplemented, "secret reveal needs backend integration")
		return
	}
	secret, err := provider.Secret()
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secret": secret})
}

func (s *Server) saveTopology(w http.ResponseWriter, r *http.Request) {
	data, err := readBody(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var layout topology.Layout
	if err := decodeStrict(data, &layout); err != nil {
		writeError(w, http.StatusBadRequest, "invalid topology: "+err.Error())
		return
	}
	cfg, err := s.backend.Config()
	if err != nil {
		writeBackendError(w, err)
		return
	}
	next := *cfg
	next.LayoutVersion = layout.Version
	next.Monitors = append([]topology.Monitor(nil), layout.Monitors...)
	next.Neighbors = cloneTopologyMap(layout.Neighbors)
	if err := next.Validate(); err != nil {
		writeBackendError(w, err)
		return
	}
	payload, err := json.Marshal(&next)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.backend.SetConfig(payload); err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true, "restart_required": true})
}

func cloneTopologyMap(src topology.Map) topology.Map {
	if src == nil {
		return topology.Map{}
	}
	dst := make(topology.Map, len(src))
	for monitorID, byEdge := range src {
		edges := make(map[topology.Edge]topology.Neighbor, len(byEdge))
		for edge, neighbor := range byEdge {
			edges[edge] = neighbor
		}
		dst[monitorID] = edges
	}
	return dst
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, fmt.Errorf("request body too large")
	}
	return data, nil
}

func decodeStrict(data []byte, target any) error {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	if err := dec.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("unexpected data after JSON object")
	}
	return nil
}

func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	methodNotAllowed(w, method)
	return false
}

func methodNotAllowed(w http.ResponseWriter, allowed ...string) {
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func writeBackendError(w http.ResponseWriter, err error) {
	writeError(w, http.StatusBadRequest, err.Error())
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
