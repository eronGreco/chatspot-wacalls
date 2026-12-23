package main

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
)

type clinicConfig struct {
	SessionID string
	BaseURL   string
	Secret    string
}

func loadClinicConfig() (*clinicConfig, error) {
	id := strings.TrimSpace(os.Getenv("CLINIC_SESSION_ID"))
	if id == "" {
		return nil, nil
	}
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(id) {
		return nil, fmt.Errorf("invalid clinic session configuration")
	}
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("CLINIC_CALLS_URL")), "/")
	if base != "https://mensageria.anamelloestetica.com.br" {
		return nil, fmt.Errorf("invalid clinic recording destination")
	}
	secret, err := os.ReadFile(os.Getenv("CLINIC_CALLS_SECRET_FILE"))
	if err != nil {
		return nil, fmt.Errorf("clinic call authorization is unavailable")
	}
	key := strings.TrimSpace(string(secret))
	if len(key) < 40 || len(key) > 512 {
		return nil, fmt.Errorf("invalid clinic call authorization")
	}
	return &clinicConfig{SessionID: id, BaseURL: base, Secret: key}, nil
}

func (s *server) clinicAuthorized(r *http.Request) bool {
	return s.clinic != nil && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Clinic-Calls-Key")), []byte(s.clinic.Secret)) == 1
}

func (s *server) protectClinic(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.clinic != nil {
			prefix := "/api/sessions/" + s.clinic.SessionID
			if (r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/")) && !s.clinicAuthorized(r) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "session access denied"})
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}
