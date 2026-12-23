package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCustomerRecordingSurvivesMissingAndReplacedBrowser(t *testing.T) {
	root := t.TempDir()
	rec, err := newCallRecorder(root, "BROWSER-GAP", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rec.close() })
	r := &recordingService{ctx: context.Background(), log: slog.New(slog.NewTextHandler(io.Discard, nil)), active: map[string]*callRecorder{"BROWSER-GAP": rec}}
	s := &Session{mgr: &SessionManager{recordings: r}, reg: newCallRegistry()}
	s.reg.add("BROWSER-GAP", &activeCall{})
	pcm := make([]float32, 320)
	for i := range pcm {
		pcm[i] = 0.25
	}
	// Remote audio arrives before SDP, with a browser, and after replacement.
	s.receiveCustomerPCM("BROWSER-GAP", pcm)
	first := &Bridge{}
	s.reg.setBridge("BROWSER-GAP", first)
	s.receiveCustomerPCM("BROWSER-GAP", pcm)
	s.reg.setBridge("BROWSER-GAP", &Bridge{})
	s.receiveCustomerPCM("BROWSER-GAP", pcm)
	if rec.customer.samples != 960 {
		t.Fatalf("recorded %d samples, want exactly 960", rec.customer.samples)
	}
	if rec.agent.samples != 0 {
		t.Fatal("remote audio attributed to agent")
	}
	if first.OnServerPCM != nil {
		t.Fatal("bridge must not own the recording tap")
	}
	if err := rec.close(); err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(filepath.Join(rec.dir, "customer.pcm"))
	if err != nil || len(bytes) != 1920 {
		t.Fatalf("customer track bytes=%d err=%v", len(bytes), err)
	}
}
