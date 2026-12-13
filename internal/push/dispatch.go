package push

// CANT-52 — from "a message was committed" to the wakes it causes. Fed by the
// NOTIFY listener, off its goroutine: a slow or unreachable FCM delays no
// delivery over a socket.
//
// BEST EFFORT. A wake lost to a full queue, a send that fails, a restart or a
// listener gap is not retried. Nothing is lost by it: the message is stored,
// and the next wake or launch syncs it. This assumes one server process, as
// the deployment has; two would each send.

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/google/uuid"
)

const (
	dispatchQueue   = 1024
	dispatchWorkers = 4
)

// Registry is the store's half of a dispatch.
type Registry interface {
	PushTokensForMessage(ctx context.Context, conversationID uuid.UUID, seq int64) ([]string, error)
	ForgetPushToken(ctx context.Context, token string) error
}

type message struct {
	conversation uuid.UUID
	seq          int64
}

// Dispatcher sends the wakes for new messages.
type Dispatcher struct {
	registry Registry
	wake     func(context.Context, string) error
	logger   *slog.Logger
	queue    chan message
}

// NewDispatcher sends through sender. Run it.
func NewDispatcher(registry Registry, sender *Sender, logger *slog.Logger) *Dispatcher {
	return &Dispatcher{registry: registry, wake: sender.Wake, logger: logger, queue: make(chan message, dispatchQueue)}
}

// Message queues the wakes for one new message. It never blocks.
func (d *Dispatcher) Message(conversationID uuid.UUID, seq int64) {
	select {
	case d.queue <- message{conversationID, seq}:
	default:
		d.logger.Warn("push queue full, wake dropped", "conversation_id", conversationID, "seq", seq)
	}
}

// Run sends what is queued until ctx ends.
func (d *Dispatcher) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range dispatchWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case m := <-d.queue:
					d.send(ctx, m)
				}
			}
		}()
	}
	wg.Wait()
}

// send wakes every recipient of one message. No line here names a token.
func (d *Dispatcher) send(ctx context.Context, m message) {
	tokens, err := d.registry.PushTokensForMessage(ctx, m.conversation, m.seq)
	if err != nil {
		d.logger.Warn("push recipients failed", "conversation_id", m.conversation, "seq", m.seq, "error", err)
		return
	}
	for _, token := range tokens {
		err := d.wake(ctx, token)
		switch {
		case err == nil:
		case errors.Is(err, ErrUnregistered):
			if err := d.registry.ForgetPushToken(ctx, token); err != nil {
				d.logger.Warn("forgetting a dead push token failed", "error", err)
			}
		default:
			d.logger.Warn("wake failed", "conversation_id", m.conversation, "seq", m.seq, "error", err)
		}
	}
}
