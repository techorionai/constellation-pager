// Package channelsecrets is the port of the secrets of the notification
// channels: the webhook URL and the signing secrets.
package channelsecrets

import (
	"context"
	"errors"
)

// The slots of a channel.
const (
	SlotURL             = "url"
	SlotSigningCurrent  = "signing/current"
	SlotSigningPrevious = "signing/previous"
)

// Errors of the store.
var (
	// ErrNotFound means that the secret does not exist.
	ErrNotFound = errors.New("secret not found")
	// ErrUnreadable means that the secret exists but cannot be opened, for example
	// after the removal of an old master key.
	ErrUnreadable = errors.New("secret cannot be opened")
)

// Store keeps the secrets of the channels with envelope encryption. A method that
// changes data joins the transaction in the context.
type Store interface {
	Put(ctx context.Context, channelID, slot, value string) error
	Get(ctx context.Context, channelID, slot string) (string, error)
	// Delete deletes the secret. A secret that does not exist is no error.
	Delete(ctx context.Context, channelID, slot string) error
}
