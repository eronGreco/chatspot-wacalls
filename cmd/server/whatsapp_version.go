package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waWa6"
	waStore "github.com/polymorfa/hypermeow/store"
	"github.com/polymorfa/hypermeow/types/events"
)

const (
	waVersionCheckInterval = 30 * time.Minute
	waVersionLookupSpacing = time.Minute
	waVersionRetryInterval = 15 * time.Second
)

type whatsappVersions struct {
	log        *slog.Logger
	version    atomic.Value
	lookupMu   sync.Mutex
	lastLookup time.Time
	fetch      func(context.Context) (*waStore.WAVersionContainer, error)
}

func newWhatsAppVersions(log *slog.Logger) *whatsappVersions {
	v := &whatsappVersions{log: log, fetch: func(ctx context.Context) (*waStore.WAVersionContainer, error) {
		return whatsmeow.GetLatestVersion(ctx, nil)
	}}
	// Keep the last verified public revision available during an outage.
	bundled := waStore.WAVersionContainer{2, 3000, 1058320968}
	version := waStore.GetWAVersion()
	if version.LessThan(bundled) {
		version = bundled
	}
	v.version.Store(version)
	return v
}

func (v *whatsappVersions) current() waStore.WAVersionContainer {
	return v.version.Load().(waStore.WAVersionContainer)
}

func (v *whatsappVersions) refresh(ctx context.Context) {
	v.lookupMu.Lock()
	defer v.lookupMu.Unlock()
	if ctx.Err() != nil || time.Since(v.lastLookup) < waVersionLookupSpacing {
		return
	}
	v.lastLookup = time.Now()
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	latest, err := v.fetch(lookupCtx)
	if err != nil || latest == nil {
		v.log.Warn("WhatsApp Web version lookup failed; retaining current version")
		return
	}
	previous := v.current()
	if previous.LessThan(*latest) {
		v.version.Store(*latest)
		v.log.Info("WhatsApp Web version updated", "previous", previous.String(), "version", latest.String())
	}
}

func (v *whatsappVersions) watch(ctx context.Context) {
	ticker := time.NewTicker(waVersionCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			v.refresh(ctx)
		}
	}
}

func (s *Session) watchClientVersion(client *whatsmeow.Client) {
	versions := s.mgr.versions
	ctx, cancel := context.WithCancel(s.mgr.appCtx)
	s.mu.Lock()
	s.cancelVersionWorker = cancel
	s.mu.Unlock()

	var lastHandshake atomic.Value
	lastHandshake.Store(versions.current())
	client.GetClientPayload = func() *waWa6.ClientPayload {
		version := versions.current()
		lastHandshake.Store(version)
		payload := client.Store.GetClientPayload()
		payload.UserAgent.AppVersion = version.ProtoAppVersion()
		if pairing := payload.GetDevicePairingData(); pairing != nil {
			hash := version.Hash()
			pairing.BuildHash = hash[:]
		}
		return payload
	}
	rejected := make(chan waStore.WAVersionContainer, 1)
	client.AddEventHandler(func(event any) {
		if _, ok := event.(*events.ClientOutdated); !ok || ctx.Err() != nil || client.Store.GetJID().IsEmpty() {
			return
		}
		select {
		case rejected <- lastHandshake.Load().(waStore.WAVersionContainer):
		default:
		}
	})
	go s.recoverOnVersionRejection(ctx, client, rejected, client.ConnectContext)
}

func (s *Session) stopVersionRecovery() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancelVersionWorker != nil {
		s.cancelVersionWorker()
	}
}

func (s *Session) recoverOnVersionRejection(ctx context.Context, client *whatsmeow.Client, rejected <-chan waStore.WAVersionContainer, connect func(context.Context) error) {
	versions := s.mgr.versions
	for {
		select {
		case <-ctx.Done():
			return
		case failedVersion := <-rejected:
			s.mu.Lock()
			if ctx.Err() != nil || s.auth.State == "logged_out" {
				s.mu.Unlock()
				continue
			}
			updating := AuthSnapshot{State: "updating", Paired: true}
			s.auth = updating
			s.mu.Unlock()
			s.publishAuth(updating)
			s.log.Warn("WhatsApp rejected version; waiting for a newer revision", "version", failedVersion.String())
			ticker := time.NewTicker(waVersionRetryInterval)
		retry:
			for ctx.Err() == nil && !client.Store.GetJID().IsEmpty() {
				s.mu.Lock()
				updating := s.auth.State == "updating"
				s.mu.Unlock()
				if !updating {
					break
				}
				versions.refresh(ctx)
				// The provider closes a rejected socket. Do not reset a functioning
				// connection or interrupt a call to apply a new revision.
				if failedVersion.LessThan(versions.current()) && !client.IsConnected() && s.reg.count() == 0 {
					err := connect(ctx)
					if err == nil || errors.Is(err, whatsmeow.ErrAlreadyConnected) {
						break
					}
					s.log.Warn("WhatsApp reconnect after version update failed")
				}
				select {
				case <-ctx.Done():
					break retry
				case <-ticker.C:
				}
			}
			ticker.Stop()
		}
	}
}
