package commands

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/techorionai/constellation-platform-go/audit"
	"github.com/techorionai/constellation-platform-go/auth"
	"github.com/techorionai/constellation-platform-go/transaction"
	"github.com/techorionai/constellation-platform-go/webhook"

	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/channelsecrets"
	"github.com/techorionai/constellation-pager/internal/ports/channelstore"
	"github.com/techorionai/constellation-pager/internal/ports/urlcheck"
)

// ChannelDeps are the dependencies of the channel commands.
type ChannelDeps struct {
	NotifyDeps
	URLs urlcheck.Checker
	// NewSecret makes a signing secret. A nil value means webhook.GenerateSecret.
	NewSecret func() string
}

func (d *ChannelDeps) check() error {
	if d.URLs == nil {
		return errors.New("make the channel command: the URL checker is required")
	}
	if d.NewSecret == nil {
		d.NewSecret = webhook.GenerateSecret
	}
	return d.NotifyDeps.check()
}

// mapChannelError maps the errors of the store that all commands share.
func mapChannelError(err error) error {
	switch {
	case errors.Is(err, channelstore.ErrNotFound):
		return apperrors.NewNotFound(CodeChannelNotFound, "The notification channel does not exist.")
	case errors.Is(err, channelstore.ErrNameTaken):
		return apperrors.NewConflict(CodeChannelNameUsed, "A notification channel with this name exists.")
	}
	return nil
}

// checkURL checks a webhook URL with the address rules. The error names the field
// /url.
func (d ChannelDeps) checkURL(raw string) *domain.Violation {
	err := d.URLs.Check(raw)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, urlcheck.ErrAddressRefused):
		return &domain.Violation{Code: domain.CodeWebhookURLRefused, Fields: []domain.FieldIssue{{
			Field: "/url", Code: domain.FieldInvalidFormat, Message: "The address of the URL is not allowed.",
		}}}
	default:
		return &domain.Violation{Code: domain.CodeInvalidWebhookURL, Fields: []domain.FieldIssue{{
			Field: "/url", Code: domain.FieldInvalidFormat, Message: "The URL is not valid.",
		}}}
	}
}

// channelAudit makes the audit entry of a change of a channel. The entry has the
// ID, the name, the kind, the format, and the changed fields. It has no URL, no
// address, and no secret (plan 003 D13).
func channelAudit(action, summary string, c domain.Channel, extra map[string]any, now time.Time) audit.Entry {
	details := map[string]any{"channelId": c.ID, "name": c.Name, "kind": string(c.Kind)}
	if c.Format != "" {
		details["format"] = string(c.Format)
	}
	for k, v := range extra {
		details[k] = v
	}
	return audit.Entry{
		Action: action, Target: &audit.Target{Type: TargetChannel, ID: c.ID}, Summary: summary, Details: details, Time: now,
	}
}

// ChannelWithSecret is a channel and its signing secret. The secret is in the
// result of a create and of a rotation only. It is empty for a channel with no
// signing secret.
type ChannelWithSecret struct {
	Channel domain.Channel
	Secret  string
}

// CreateChannel is the command that creates a channel.
type CreateChannel struct {
	Principal auth.Principal
	Input     domain.ChannelInput
}

// CreateChannelHandler runs CreateChannel.
type CreateChannelHandler struct{ d ChannelDeps }

// NewCreateChannel makes the handler.
func NewCreateChannel(d ChannelDeps) (*CreateChannelHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &CreateChannelHandler{d: d}, nil
}

// Execute creates the channel. A field that is not valid gives a 422 error. A
// name that exists gives a 409 error. The URL goes to the secrets store.
func (h *CreateChannelHandler) Execute(ctx context.Context, cmd CreateChannel) (ChannelWithSecret, error) {
	in := cmd.Input.WithDefaults()
	v := in.Validate()
	if v == nil && in.Kind == domain.ChannelWebhook {
		v = h.d.checkURL(in.URL)
	}
	if v != nil {
		h.d.refuse(ctx, cmd.Principal, ActionChannelCreate, "", "", v.Code, "Notification channel create refused")
		return ChannelWithSecret{}, violation(v)
	}
	id, err := h.d.NewID()
	if err != nil {
		return ChannelWithSecret{}, fmt.Errorf("make the notification channel ID: %w", err)
	}
	now := timestamp(h.d.Now)
	c := domain.Channel{
		ID: id, Name: in.Name, Kind: in.Kind, Enabled: *in.Enabled, MinSeverity: in.MinSeverity,
		NotifyOn: in.NotifyOn, Addresses: in.Addresses, Format: in.Format, CreatedAt: now, UpdatedAt: now,
	}
	if !c.Enabled {
		c.DisabledReason = domain.DisabledReasonAdmin
	}
	var secret string
	if in.Kind == domain.ChannelWebhook {
		c.URLHost = domain.URLHost(in.URL)
		if in.Format == domain.FormatGeneric {
			secret = h.d.NewSecret()
			c.HasSigningSecret = true
		}
	}
	err = h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := h.d.Channels.Create(ctx, c); err != nil {
			return err
		}
		if in.Kind == domain.ChannelWebhook {
			if err := h.d.Secrets.Put(ctx, c.ID, channelsecrets.SlotURL, in.URL); err != nil {
				return err
			}
		}
		if secret != "" {
			if err := h.d.Secrets.Put(ctx, c.ID, channelsecrets.SlotSigningCurrent, secret); err != nil {
				return err
			}
		}
		return h.d.writeAudit(ctx, channelAudit(ActionChannelCreate, "Notification channel created", c, nil, now))
	}, transaction.Name("notification_channel_create"))
	if mapped := mapChannelError(err); mapped != nil {
		return ChannelWithSecret{}, mapped
	}
	if err != nil {
		return ChannelWithSecret{}, h.d.failure(ctx, err)
	}
	return ChannelWithSecret{Channel: c, Secret: secret}, nil
}

// UpdateChannel is the command that changes a channel.
type UpdateChannel struct {
	Principal auth.Principal
	// ID is the ID of the channel, in lower case text form.
	ID     string
	Update domain.ChannelUpdate
}

// UpdateChannelHandler runs UpdateChannel.
type UpdateChannelHandler struct{ d ChannelDeps }

// NewUpdateChannel makes the handler.
func NewUpdateChannel(d ChannelDeps) (*UpdateChannelHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &UpdateChannelHandler{d: d}, nil
}

// Execute changes the channel. A body with no field gives a 400 error. A field
// that is not valid, or a field of the other kind, gives a 422 error.
func (h *UpdateChannelHandler) Execute(ctx context.Context, cmd UpdateChannel) (domain.Channel, error) {
	if cmd.Update.Empty() {
		return domain.Channel{}, apperrors.NewBadRequest(CodeEmptyUpdate, "The request has no field to change.")
	}
	cur, err := h.d.Channels.Get(ctx, cmd.ID)
	if mapped := mapChannelError(err); mapped != nil {
		return domain.Channel{}, mapped
	}
	if err != nil {
		return domain.Channel{}, h.d.failure(ctx, err)
	}
	v := cmd.Update.Validate(cur.Kind)
	if v == nil && cmd.Update.URL != nil {
		v = h.d.checkURL(*cmd.Update.URL)
	}
	if v != nil {
		h.d.refuse(ctx, cmd.Principal, ActionChannelUpdate, TargetChannel, cmd.ID, v.Code, "Notification channel update refused")
		return domain.Channel{}, violation(v)
	}
	var out domain.Channel
	err = h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		c, err := h.d.Channels.GetForUpdate(ctx, cmd.ID)
		if err != nil {
			return err
		}
		now := timestamp(h.d.Now)
		c = cmd.Update.Apply(c, now)
		if cmd.Update.URL != nil {
			if err := h.d.Secrets.Put(ctx, c.ID, channelsecrets.SlotURL, *cmd.Update.URL); err != nil {
				return err
			}
			c.URLHost = domain.URLHost(*cmd.Update.URL)
		}
		if err := h.d.Channels.Update(ctx, c); err != nil {
			return err
		}
		out = c
		return h.d.writeAudit(ctx, channelAudit(ActionChannelUpdate, "Notification channel changed", c,
			map[string]any{"fields": cmd.Update.Fields()}, now))
	}, transaction.Name("notification_channel_update"))
	if mapped := mapChannelError(err); mapped != nil {
		return domain.Channel{}, mapped
	}
	if err != nil {
		return domain.Channel{}, h.d.failure(ctx, err)
	}
	return out, nil
}

// DeleteChannel is the command that deletes a channel.
type DeleteChannel struct {
	// ID is the ID of the channel, in lower case text form.
	ID string
}

// DeleteChannelHandler runs DeleteChannel.
type DeleteChannelHandler struct{ d ChannelDeps }

// NewDeleteChannel makes the handler.
func NewDeleteChannel(d ChannelDeps) (*DeleteChannelHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &DeleteChannelHandler{d: d}, nil
}

// Execute deletes the channel and its secrets. Each notification that is not
// sent gets the status failed with the code channel_deleted (plan 003 D14). The
// log rows stay.
func (h *DeleteChannelHandler) Execute(ctx context.Context, cmd DeleteChannel) (struct{}, error) {
	var failed int
	var ch domain.Channel
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		c, err := h.d.Channels.GetForUpdate(ctx, cmd.ID)
		if err != nil {
			return err
		}
		ch = c
		now := timestamp(h.d.Now)
		rows, err := h.d.Notifications.FailPending(ctx, c.ID, domain.FailChannelDeleted, now)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if err := h.d.recordFailed(ctx, r.NotificationID, r.AlertID, r.ChannelID, 0, domain.FailChannelDeleted, now); err != nil {
				return err
			}
		}
		failed = len(rows)
		for _, slot := range []string{channelsecrets.SlotURL, channelsecrets.SlotSigningCurrent, channelsecrets.SlotSigningPrevious} {
			if err := h.d.Secrets.Delete(ctx, c.ID, slot); err != nil {
				return err
			}
		}
		if err := h.d.Channels.Delete(ctx, c.ID); err != nil {
			return err
		}
		return h.d.writeAudit(ctx, channelAudit(ActionChannelDelete, "Notification channel deleted", c,
			map[string]any{"failedNotifications": len(rows)}, now))
	}, transaction.Name("notification_channel_delete"))
	if mapped := mapChannelError(err); mapped != nil {
		return struct{}{}, mapped
	}
	if err != nil {
		return struct{}{}, h.d.failure(ctx, err)
	}
	for range failed {
		h.d.Metrics.record(ctx, ch.Kind, ch.Format, ResultFailed)
	}
	return struct{}{}, nil
}

// TestChannel is the command that queues a test notification.
type TestChannel struct {
	// ID is the ID of the channel, in lower case text form.
	ID string
}

// TestChannelHandler runs TestChannel.
type TestChannelHandler struct{ d ChannelDeps }

// NewTestChannel makes the handler.
func NewTestChannel(d ChannelDeps) (*TestChannelHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &TestChannelHandler{d: d}, nil
}

// Execute adds one pending test notification. A channel that is disabled gives a
// 409 error.
func (h *TestChannelHandler) Execute(ctx context.Context, cmd TestChannel) (domain.Notification, error) {
	var out domain.Notification
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		c, err := h.d.Channels.GetForUpdate(ctx, cmd.ID)
		if err != nil {
			return err
		}
		if !c.Enabled {
			return errChannelDisabled
		}
		id, err := h.d.NewID()
		if err != nil {
			return fmt.Errorf("make the notification ID: %w", err)
		}
		now := timestamp(h.d.Now)
		out = domain.Notification{
			ID: id, ChannelID: c.ID, Trigger: domain.TriggerTest, Status: domain.NotificationPending,
			NextAttemptAt: now, CreatedAt: now, UpdatedAt: now,
		}
		if err := h.d.Notifications.Insert(ctx, []domain.Notification{out}); err != nil {
			return err
		}
		return h.d.writeAudit(ctx, channelAudit(ActionChannelTest, "Notification channel test queued", c,
			map[string]any{"notificationId": id}, now))
	}, transaction.Name("notification_channel_test"))
	switch {
	case errors.Is(err, errChannelDisabled):
		return domain.Notification{}, apperrors.NewConflict(CodeChannelDisabled, "The notification channel is disabled.")
	case err != nil:
		if mapped := mapChannelError(err); mapped != nil {
			return domain.Notification{}, mapped
		}
		return domain.Notification{}, h.d.failure(ctx, err)
	}
	return out, nil
}

var (
	errChannelDisabled = errors.New("the notification channel is disabled")
	errNoSecret        = errors.New("the channel has no signing secret")
)

// RotateChannelSecret is the command that makes a new signing secret.
type RotateChannelSecret struct {
	// ID is the ID of the channel, in lower case text form.
	ID string
}

// RotateChannelSecretHandler runs RotateChannelSecret.
type RotateChannelSecretHandler struct{ d ChannelDeps }

// NewRotateChannelSecret makes the handler.
func NewRotateChannelSecret(d ChannelDeps) (*RotateChannelSecretHandler, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	return &RotateChannelSecretHandler{d: d}, nil
}

// Execute makes a new signing secret. The previous secret also signs for 24
// hours. A channel with no signing secret gives a 409 error.
func (h *RotateChannelSecretHandler) Execute(ctx context.Context, cmd RotateChannelSecret) (ChannelWithSecret, error) {
	secret := h.d.NewSecret()
	var out domain.Channel
	err := h.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		c, err := h.d.Channels.GetForUpdate(ctx, cmd.ID)
		if err != nil {
			return err
		}
		if !c.HasSigningSecret {
			return errNoSecret
		}
		now := timestamp(h.d.Now)
		old, err := h.d.Secrets.Get(ctx, c.ID, channelsecrets.SlotSigningCurrent)
		switch {
		case err == nil:
			if err := h.d.Secrets.Put(ctx, c.ID, channelsecrets.SlotSigningPrevious, old); err != nil {
				return err
			}
			exp := now.Add(domain.SecretGracePeriod)
			c.PreviousSecretExpiresAt = &exp
		case errors.Is(err, channelsecrets.ErrNotFound) || errors.Is(err, channelsecrets.ErrUnreadable):
			// The old secret is not there or cannot be opened. The new secret signs
			// alone.
			if err := h.d.Secrets.Delete(ctx, c.ID, channelsecrets.SlotSigningPrevious); err != nil {
				return err
			}
			c.PreviousSecretExpiresAt = nil
		default:
			return err
		}
		if err := h.d.Secrets.Put(ctx, c.ID, channelsecrets.SlotSigningCurrent, secret); err != nil {
			return err
		}
		c.UpdatedAt = now
		if err := h.d.Channels.Update(ctx, c); err != nil {
			return err
		}
		out = c
		return h.d.writeAudit(ctx, channelAudit(ActionChannelRotateSecret, "Notification channel signing secret rotated", c, nil, now))
	}, transaction.Name("notification_channel_rotate_secret"))
	switch {
	case errors.Is(err, errNoSecret):
		return ChannelWithSecret{}, apperrors.NewConflict(CodeNoSigningSecret, "The notification channel has no signing secret.")
	case err != nil:
		if mapped := mapChannelError(err); mapped != nil {
			return ChannelWithSecret{}, mapped
		}
		return ChannelWithSecret{}, h.d.failure(ctx, err)
	}
	return ChannelWithSecret{Channel: out, Secret: secret}, nil
}
