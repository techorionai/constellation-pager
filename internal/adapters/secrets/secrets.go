// Package secrets is the adapter of the channel secrets on the secrets store of
// platform-go.
package secrets

import (
	"context"
	"errors"

	"github.com/techorionai/constellation-platform-go/secrets"

	"github.com/techorionai/constellation-pager/internal/ports/channelsecrets"
)

// Store keeps the secrets of the channels with envelope encryption.
type Store struct {
	svc *secrets.Service
}

var _ channelsecrets.Store = (*Store)(nil)

// New makes the store.
func New(svc *secrets.Service) *Store { return &Store{svc: svc} }

// Name returns the name of a secret in the secrets store.
func Name(channelID, slot string) string { return "channels/" + channelID + "/" + slot }

// Put stores the value of the slot of the channel.
func (s *Store) Put(ctx context.Context, channelID, slot, value string) error {
	return s.svc.Put(ctx, Name(channelID, slot), []byte(value))
}

// Get returns the value of the slot.
func (s *Store) Get(ctx context.Context, channelID, slot string) (string, error) {
	v, err := s.svc.Get(ctx, Name(channelID, slot))
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		return "", channelsecrets.ErrNotFound
	case errors.Is(err, secrets.ErrUnknownKey), errors.Is(err, secrets.ErrDecrypt), errors.Is(err, secrets.ErrUnsupportedFormat):
		return "", channelsecrets.ErrUnreadable
	case err != nil:
		return "", err
	}
	return string(v), nil
}

// Delete deletes the value of the slot. A value that does not exist is no error.
func (s *Store) Delete(ctx context.Context, channelID, slot string) error {
	err := s.svc.Delete(ctx, Name(channelID, slot))
	if errors.Is(err, secrets.ErrNotFound) {
		return nil
	}
	return err
}
