package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	waStore "github.com/polymorfa/hypermeow/store"
	"github.com/polymorfa/hypermeow/types"
)

func TestWhatsAppVersionRefreshKeepsKnownGoodRevision(t *testing.T) {
	versions := newWhatsAppVersions(slog.Default())
	initial := versions.current()
	older, newer := initial, initial
	older[2]--
	newer[2]++

	for _, check := range []struct {
		candidate waStore.WAVersionContainer
		err       error
		want      waStore.WAVersionContainer
	}{
		{candidate: newer, want: newer},
		{candidate: older, want: newer},
		{err: errors.New("version source unavailable"), want: newer},
	} {
		versions.lastLookup = time.Time{}
		versions.fetch = func(context.Context) (*waStore.WAVersionContainer, error) {
			return &check.candidate, check.err
		}
		versions.refresh(context.Background())
		if got := versions.current(); got != check.want {
			t.Fatalf("current version = %s, want %s", got.String(), check.want.String())
		}
	}
}

func TestNextWhatsAppHandshakeUsesNewVersionWithoutReplacingDevice(t *testing.T) {
	mgr := newTestManager(t)
	session := mgr.addUnconnected(t, "Test")
	first := mgr.versions.current()
	second := first
	second[2]++

	before := session.client.GetClientPayload()
	mgr.versions.version.Store(second)
	after := session.client.GetClientPayload()
	hash := second.Hash()

	if got := after.GetUserAgent().GetAppVersion().GetTertiary(); got != second[2] {
		t.Fatalf("handshake revision = %d, want %d", got, second[2])
	}
	if !bytes.Equal(after.GetDevicePairingData().GetBuildHash(), hash[:]) ||
		!bytes.Equal(before.GetDevicePairingData().GetEIdent(), after.GetDevicePairingData().GetEIdent()) {
		t.Fatal("registration hash and device identity did not match the new revision and existing device")
	}
}

func TestWhatsAppVersionRejectionReconnectsTheExistingSession(t *testing.T) {
	mgr := newTestManager(t)
	session := mgr.addUnconnected(t, "Test")
	jid := types.NewJID("5511999999999", types.DefaultUserServer)
	session.client.Store.ID = &jid
	first := mgr.versions.current()
	second := first
	second[2]++
	mgr.versions.fetch = func(context.Context) (*waStore.WAVersionContainer, error) {
		return &second, nil
	}

	ctx, cancel := context.WithTimeout(mgr.appCtx, 3*time.Second)
	defer cancel()
	rejected := make(chan waStore.WAVersionContainer, 1)
	rejected <- first
	observed := make(chan waStore.WAVersionContainer, 1)
	go session.recoverOnVersionRejection(ctx, session.client, rejected, func(context.Context) error {
		observed <- mgr.versions.current()
		return nil
	})

	select {
	case got := <-observed:
		if got != second || session.info().State != "updating" || session.client.Store.GetJID() != jid {
			t.Fatalf("unexpected recovery state: version=%s state=%s", got.String(), session.info().State)
		}
	case <-ctx.Done():
		t.Fatal("reconnect was not triggered after detecting the newer revision")
	}
}
