package queries

import (
	"context"
	"errors"

	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/alertstore"
	"github.com/techorionai/constellation-pager/internal/ports/channelstore"
	"github.com/techorionai/constellation-pager/internal/ports/notificationstore"
)

// Codes of the Problem of the channel queries.
const (
	CodeChannelNotFound = "notification_channel_not_found"
)

func mapChannelStoreError(err error) error {
	if errors.Is(err, channelstore.ErrUnavailable) || errors.Is(err, notificationstore.ErrUnavailable) {
		return apperrors.NewUnavailable()
	}
	return err
}

// GetChannel reads one notification channel.
type GetChannel struct {
	// ID is the ID of the channel, in lower case text form.
	ID string
}

// GetChannelHandler runs GetChannel.
type GetChannelHandler struct{ store channelstore.Store }

// NewGetChannel makes the handler.
func NewGetChannel(s channelstore.Store) *GetChannelHandler { return &GetChannelHandler{store: s} }

// Execute returns the channel, or a 404 error. The channel has no URL and no
// secret.
func (h *GetChannelHandler) Execute(ctx context.Context, q GetChannel) (domain.Channel, error) {
	c, err := h.store.Get(ctx, q.ID)
	switch {
	case errors.Is(err, channelstore.ErrNotFound):
		return domain.Channel{}, apperrors.NewNotFound(CodeChannelNotFound, "The notification channel does not exist.")
	case err != nil:
		return domain.Channel{}, mapChannelStoreError(err)
	}
	return c, nil
}

// ListChannels reads a page of notification channels, newest first.
type ListChannels struct {
	// PageSize is nil for the default size.
	PageSize *int
	// PageToken is the token of the previous page, or empty.
	PageToken string
}

// ListChannelsResult is a page of channels.
type ListChannelsResult struct {
	Items         []domain.Channel
	NextPageToken string
}

// ListChannelsHandler runs ListChannels.
type ListChannelsHandler struct{ store channelstore.Store }

// NewListChannels makes the handler.
func NewListChannels(s channelstore.Store) *ListChannelsHandler {
	return &ListChannelsHandler{store: s}
}

// Execute returns a page. A page size or a token that is not valid gives a 400
// error.
func (h *ListChannelsHandler) Execute(ctx context.Context, q ListChannels) (ListChannelsResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListChannelsResult{}, err
	}
	var cur *channelstore.Cursor
	if q.PageToken != "" {
		p, err := decodePageToken(OpChannelsList, filters{}, q.PageToken)
		if err != nil {
			return ListChannelsResult{}, apperrors.NewBadRequest(CodeInvalidPageToken, "The page token is not valid.")
		}
		cur = &channelstore.Cursor{At: p.At, ID: p.ID}
	}
	items, err := h.store.List(ctx, cur, size+1)
	if err != nil {
		return ListChannelsResult{}, mapChannelStoreError(err)
	}
	var next string
	if len(items) > size {
		items = items[:size]
		last := items[len(items)-1]
		next = encodePageToken(OpChannelsList, filters{}, position{At: last.CreatedAt, ID: last.ID})
	}
	return ListChannelsResult{Items: items, NextPageToken: next}, nil
}

// ListNotifications reads a page of the notifications of a channel or of an
// alert, newest first.
type ListNotifications struct {
	// ChannelID or AlertID is the ID of the parent, in lower case text form. Set
	// one of them.
	ChannelID string
	AlertID   string
	// PageSize is nil for the default size.
	PageSize *int
	// PageToken is the token of the previous page, or empty.
	PageToken string
}

// ListNotificationsResult is a page of notifications.
type ListNotificationsResult struct {
	Items         []domain.Notification
	NextPageToken string
}

// ListNotificationsHandler runs ListNotifications.
type ListNotificationsHandler struct {
	notifications notificationstore.Store
	channels      channelstore.Store
	alerts        alertstore.Store
}

// NewListNotifications makes the handler.
func NewListNotifications(n notificationstore.Store, c channelstore.Store, a alertstore.Store) *ListNotificationsHandler {
	return &ListNotificationsHandler{notifications: n, channels: c, alerts: a}
}

// Execute returns a page, or a 404 error if the channel or the alert does not
// exist. The token belongs to one parent and one operation.
func (h *ListNotificationsHandler) Execute(ctx context.Context, q ListNotifications) (ListNotificationsResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListNotificationsResult{}, err
	}
	op, parent := OpAlertNotificationsList, q.AlertID
	if q.ChannelID != "" {
		op, parent = OpChannelNotificationsList, q.ChannelID
	}
	cursor, err := after(op, filters{Alert: parent}, q.PageToken)
	if err != nil {
		return ListNotificationsResult{}, err
	}
	var items []domain.Notification
	if q.ChannelID != "" {
		if _, err := h.channels.Get(ctx, q.ChannelID); err != nil {
			if errors.Is(err, channelstore.ErrNotFound) {
				return ListNotificationsResult{}, apperrors.NewNotFound(CodeChannelNotFound, "The notification channel does not exist.")
			}
			return ListNotificationsResult{}, mapChannelStoreError(err)
		}
		items, err = h.notifications.ListByChannel(ctx, q.ChannelID, toNotificationCursor(cursor), size+1)
	} else {
		if _, err := h.alerts.Get(ctx, q.AlertID); err != nil {
			if errors.Is(err, alertstore.ErrNotFound) {
				return ListNotificationsResult{}, apperrors.NewNotFound(CodeAlertNotFound, "The alert does not exist.")
			}
			return ListNotificationsResult{}, mapStoreError(err)
		}
		items, err = h.notifications.ListByAlert(ctx, q.AlertID, toNotificationCursor(cursor), size+1)
	}
	if err != nil {
		return ListNotificationsResult{}, mapChannelStoreError(err)
	}
	res := ListNotificationsResult{Items: items}
	if len(items) > size {
		res.Items = items[:size]
		last := res.Items[size-1]
		res.NextPageToken = encodePageToken(op, filters{Alert: parent}, position{At: last.CreatedAt, ID: last.ID})
	}
	return res, nil
}

func toNotificationCursor(c *alertstore.Cursor) *notificationstore.Cursor {
	if c == nil {
		return nil
	}
	return &notificationstore.Cursor{At: c.At, ID: c.ID}
}
