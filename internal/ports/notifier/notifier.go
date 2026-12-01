// Package notifier is the port of the output adapters that send a notification.
package notifier

import (
	"context"

	"github.com/techorionai/constellation-pager/internal/domain"
)

// Request is one send.
type Request struct {
	Channel domain.Channel
	Message domain.Message
	// URL is the webhook URL. It is empty for an email channel.
	URL string
	// Secrets are the signing secrets of a generic webhook channel: the current
	// secret and, in the grace period, the previous secret.
	Secrets []string
}

// Sender sends one notification. The result never has a URL, an address, or a text
// of the receiver.
type Sender interface {
	Send(ctx context.Context, r Request) domain.SendResult
}
