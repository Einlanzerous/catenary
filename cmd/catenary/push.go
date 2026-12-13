package main

// CANT-51 — `catenary push test <handle>`: send a wake to every device a person
// has registered, which is how an operator sees that the configured Firebase
// credential reaches a real phone. A wake carries nothing and the app shows
// nothing for one that finds no new message.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/magos/catenary/internal/config"
	"github.com/magos/catenary/internal/push"
	"github.com/magos/catenary/internal/store"
)

func runPush(args []string) error {
	if len(args) != 2 || args[0] != "test" {
		return errors.New("push: expected test <handle>")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.FCMServiceAccount == "" {
		return errors.New("push: CATENARY_FCM_SERVICE_ACCOUNT is not set, so push is off")
	}
	account, err := push.ParseAccount(cfg.FCMServiceAccount)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	pool, err := store.ConnectWithRetry(ctx, cfg.DatabaseURL, dbConnectBudget)
	if err != nil {
		return err
	}
	defer pool.Close()
	st := store.New(pool, store.DefaultLimits(), cfg.Logger(os.Stderr))
	return pushTest(ctx, st, push.NewSender(account), args[1], os.Stdout)
}

// pushTest prints one line per device, naming the device and never its token.
func pushTest(ctx context.Context, st *store.Store, sender *push.Sender, handle string, out io.Writer) error {
	targets, err := st.PushTargetsForHandle(ctx, handle)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return fmt.Errorf("push test: %q has no registered device", handle)
	}
	failed := 0
	for _, t := range targets {
		if err := sender.Wake(ctx, t.Token); err != nil {
			failed++
			fmt.Fprintf(out, "%s  failed: %v\n", t.DeviceID, err)
			continue
		}
		fmt.Fprintf(out, "%s  accepted by FCM\n", t.DeviceID)
	}
	if failed > 0 {
		return fmt.Errorf("push test: %d of %d failed", failed, len(targets))
	}
	return nil
}
