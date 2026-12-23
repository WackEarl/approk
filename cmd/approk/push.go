package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/push"
	"github.com/WackEarl/approk/internal/store"
)

// vapidFile is the generated VAPID key in the data directory.
const vapidFile = "vapid.pem"

// startPush starts Web Push and subscribes it to the engine events. It
// returns nil (and says why in the log) when push is off: disabled, or no
// contact for the push services (push.subject, or an https:// base_url).
// A configured key file that cannot be read is an error, so a typo does not
// quietly switch to a new key and orphan every subscription. Key material is
// never logged. Call it before the engine starts.
func startPush(ctx context.Context, cfg *config.Config, st *store.Store, e *engine.Engine, log *slog.Logger) (*push.Service, error) {
	if cfg.Push.Disabled {
		log.Info("push: off (push.disabled)")
		return nil, nil
	}
	subject := cfg.PushSubject()
	if subject == "" {
		log.Warn("push: off; set push.subject, or use an https:// server.base_url, to enable Web Push notifications")
		return nil, nil
	}
	var keys *push.Keys
	if f := cfg.Push.VAPIDKeyFile; f != "" {
		k, loose, err := push.LoadKey(f)
		if err != nil {
			return nil, fmt.Errorf("push.vapid_key_file: %w", err)
		}
		if loose {
			log.Warn("push: the VAPID key file is readable by other users; use mode 0600", "file", f)
		}
		keys = k
	} else {
		path := filepath.Join(cfg.Paths.Data, vapidFile)
		k, created, err := push.LoadOrCreateKey(path)
		if err != nil {
			return nil, fmt.Errorf("VAPID key: %w", err)
		}
		if created {
			log.Info("push: created a VAPID key", "file", path)
		}
		keys = k
	}
	svc, err := push.New(st, log, push.Options{
		Keys: keys, Subject: subject, Timeout: cfg.Push.Timeout.D(), Attempts: cfg.Push.Attempts,
		Backoff: cfg.Push.Backoff.D(), ApprovalTTL: cfg.Approvals.TTL.D(), DecisionTTL: cfg.Decisions.MaxTTL.D(),
	})
	if err != nil {
		return nil, errors.Join(errors.New("push"), err)
	}
	e.OnEvent(svc.Notify)
	svc.Start(ctx)
	log.Info("push: on", "subject", subject)
	return svc, nil
}
