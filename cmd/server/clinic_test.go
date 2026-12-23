package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClinicAuthorizationDoesNotGrantAccessToLegacyClients(t *testing.T) {
	clinic := &clinicConfig{SessionID: strings.Repeat("a", 32), Secret: strings.Repeat("k", 48)}
	s := &server{clinic: clinic}
	for _, tc := range []struct {
		path, key string
		status    int
	}{
		{"/api/sessions/" + clinic.SessionID + "/calls", "", 403},
		{"/api/sessions/" + clinic.SessionID + "/logout", "old-global-key", 403},
		{"/api/sessions/" + clinic.SessionID + "/history", "", 403},
		{"/api/sessions/" + clinic.SessionID + "/calls", clinic.Secret, 204},
		{"/api/sessions/other/calls", "", 204},
	} {
		r := httptest.NewRequest(http.MethodPost, tc.path, nil)
		r.Header.Set("X-Clinic-Calls-Key", tc.key)
		w := httptest.NewRecorder()
		s.protectClinic(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })).ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s returned %d, want %d", tc.path, w.Code, tc.status)
		}
	}
}

func TestClinicEventsStayOutOfLegacyStreamsAndSnapshots(t *testing.T) {
	broker := NewBroker()
	legacy := broker.subscribe("old", "clinic")
	native := broker.subscribe("new")
	defer broker.unsubscribe(legacy)
	defer broker.unsubscribe(native)
	broker.broadcast(map[string]any{"type": "incoming", "sessionId": "clinic", "id": "private-call"})
	select {
	case <-legacy.ch:
		t.Fatal("private clinic call reached the old stream")
	default:
	}
	if len(<-native.ch) == 0 {
		t.Fatal("native subscriber lost its incoming call")
	}
	for _, raw := range []string{
		`{"type":"call-list","calls":[{"sessionId":"clinic","callId":"private"},{"sessionId":"other","callId":"kept"}]}`,
		`{"type":"session-list","sessions":[{"id":"clinic"},{"id":"other"}]}`,
	} {
		filtered := withoutSession([]byte(raw), "clinic")
		if strings.Contains(string(filtered), "clinic") || !strings.Contains(string(filtered), "other") {
			t.Fatalf("invalid filtered snapshot %s", filtered)
		}
	}
	if withoutSession([]byte(`{"type":"auth-state","sessionId":"clinic","qr":"private"}`), "clinic") != nil {
		t.Fatal("clinic pairing data leaked")
	}
}

func TestClinicRecordingRouteSurvivesRecoveryAndRetainsLegacyJobs(t *testing.T) {
	root := t.TempDir()
	s := &recordingService{ctx: context.Background(), cfg: recordingConfig{RootDir: root,
		BaseURL: "https://legacy.example", Secret: "old-key", Clinic: &clinicConfig{
			SessionID: "clinic", BaseURL: "https://mensageria.anamelloestetica.com.br", Secret: "new-key"}},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), active: map[string]*callRecorder{}}
	s.start("NEWCALL", time.Now(), "clinic")
	if s.active["NEWCALL"] == nil {
		t.Fatal("recording did not start")
	}
	defer s.active["NEWCALL"].close()
	for _, tc := range []struct {
		id, session, host, secret string
	}{
		{"NEWCALL", "clinic", "mensageria.anamelloestetica.com.br", "new-key"},
		{"OLDCALL", "", "legacy.example", "old-key"},
		{"OTHERCALL", "other", "legacy.example", "old-key"},
	} {
		if tc.id != "NEWCALL" {
			dir := filepath.Join(root, tc.id)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := s.saveJob(dir, &recordingJob{CallID: tc.id, SessionID: tc.session, State: "uploading"}); err != nil {
				t.Fatal(err)
			}
		}
		for _, action := range []string{"upload-url", "confirm", "transcribe", "done", "video-status", "failed"} {
			endpoint, secret, err := s.jobEndpoint(action, tc.id)
			if err != nil || endpoint.Host != tc.host || secret != tc.secret || endpoint.Query().Get("action") != action {
				t.Fatalf("wrong route after recovery for %s/%s", tc.id, action)
			}
		}
	}
	if _, _, err := s.jobEndpoint("transcribe", "MISSING"); err == nil {
		t.Fatal("an unproven recording could fall back to the old destination")
	}
	encoded, err := os.ReadFile(filepath.Join(root, "NEWCALL", "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved recordingJob
	if json.Unmarshal(encoded, &saved) != nil || saved.SessionID != "clinic" {
		t.Fatal("session routing was not persisted")
	}
}

func TestConfiguredClinicIdentitySurvivesLoggedOutRestoreAndMissingLegacyRow(t *testing.T) {
	id := strings.Repeat("a", 32)
	key := filepath.Join(t.TempDir(), "calls-key")
	if err := os.WriteFile(key, []byte(strings.Repeat("k", 48)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLINIC_SESSION_ID", id)
	t.Setenv("CLINIC_CALLS_URL", "https://mensageria.anamelloestetica.com.br")
	t.Setenv("CLINIC_CALLS_SECRET_FILE", key)
	t.Setenv("RECORDING_ENABLED", "false")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := newServer(ctx, filepath.Join(t.TempDir(), "sessions.db"), "", 8, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.sessions.store.db.Close()
	if err = s.sessions.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	clinic, ok := s.sessions.Get(id)
	if !ok || clinic.info().State != "logged_out" {
		t.Fatal("the disconnected clinic identity was lost")
	}
	rows, err := s.sessions.store.list(ctx)
	if err != nil || len(rows) != 1 || rows[0].ID != id {
		t.Fatal("the clinic identity was not persisted")
	}
	s.sessions.unregister(id)
	if err = s.sessions.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok = s.sessions.Get(id); !ok {
		t.Fatal("the logged-out clinic was deleted during the next restore")
	}
}
