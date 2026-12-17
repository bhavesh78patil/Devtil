package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// DefaultPort is where devtil listens unless told otherwise. Keeping one
// stable port matters because coding tools save the MCP URL
// (http://127.0.0.1:<port>/mcp) in their config: a port that changes on every
// launch silently breaks every one of those entries.
const DefaultPort = 8347

// Config is the small piece of server configuration that has to be known
// before the state file is served, so it lives beside it in server.json.
type Config struct {
	Port int `json:"port"`
}

func configPath(dataDir string) string { return filepath.Join(dataDir, "server.json") }

// LoadConfig reads <data>/server.json, falling back to the defaults when it
// is missing or unreadable.
func LoadConfig(dataDir string) Config {
	c := Config{Port: DefaultPort}
	raw, err := os.ReadFile(configPath(dataDir))
	if err != nil {
		return c
	}
	var saved Config
	if json.Unmarshal(raw, &saved) == nil && saved.Port > 0 && saved.Port < 65536 {
		c.Port = saved.Port
	}
	return c
}

// SaveConfig writes <data>/server.json atomically.
func SaveConfig(dataDir string, c Config) error {
	if c.Port < 1024 || c.Port > 65535 {
		return errors.New("port must be between 1024 and 65535")
	}
	raw, _ := json.MarshalIndent(c, "", "  ")
	tmp := configPath(dataDir) + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, configPath(dataDir))
}

// SetListening tells the server where its config lives and which port it
// actually bound, so the settings page can show both.
func (s *Server) SetListening(dataDir string, port int) {
	s.dataDir, s.port = dataDir, port
}

func (s *Server) getServerSettings(w http.ResponseWriter, r *http.Request) {
	c := LoadConfig(s.dataDir)
	writeJSON(w, map[string]any{
		"port":        c.Port,
		"listening":   s.port,
		"default":     DefaultPort,
		"mcp":         fmt.Sprintf("http://127.0.0.1:%d/mcp", s.port),
		"restartNeed": s.port != c.Port,
	})
}

func (s *Server) putServerSettings(w http.ResponseWriter, r *http.Request) {
	if s.dataDir == "" {
		writeError(w, http.StatusConflict, errors.New("server settings are not available"))
		return
	}
	var c Config
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&c); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := SaveConfig(s.dataDir, c); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s.getServerSettings(w, r)
}
