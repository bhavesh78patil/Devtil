package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/bhavesh78patil/devtil/internal/logging"
	"github.com/bhavesh78patil/devtil/internal/vault"
)

func (s *Server) vault() *vault.Vault { return vault.For(filepath.Dir(s.store.Path())) }

// refile brings every file that holds credentials in line with the setting.
func (s *Server) refile() error {
	err := s.store.Refile()
	if s.flows != nil {
		err = errors.Join(err, s.flows.Refile())
	}
	return err
}

// Protect encrypts saved credentials, unless the developer switched that off
// or the system has nowhere to keep a key. Then all stays as it was.
func (s *Server) Protect() {
	v := s.vault()
	if v.Decided() && !v.On() {
		return
	}
	if err := v.Enable(s.refile); err != nil {
		logging.Logf("vault: saved credentials are not encrypted: %v", err)
	}
}

func (s *Server) getVault(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.vault().Status()) }

func (s *Server) putVault(w http.ResponseWriter, r *http.Request) {
	var in struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	change := s.vault().Disable
	if in.On {
		change = s.vault().Enable
	}
	if err := change(s.refile); err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, s.vault().Status())
}

// noSealed keeps a password that could not be decrypted from being sent to a
// system in its encrypted form.
func noSealed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/") && r.Body != nil {
			head, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			if bytes.Contains(head, []byte(vault.Prefix)) {
				writeError(w, http.StatusConflict, errors.New("the saved password cannot be decrypted: unlock your system's keychain and reload, or enter the password again"))
				return
			}
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(head), r.Body), r.Body}
		}
		next.ServeHTTP(w, r)
	})
}
