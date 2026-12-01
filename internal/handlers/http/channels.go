package httpapi

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/techorionai/constellation-pager/internal/app/commands"
	"github.com/techorionai/constellation-pager/internal/app/queries"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/handlers/apimap"
	"github.com/techorionai/constellation-pager/internal/handlers/http/gen"
)

// channelCreateBody is the flat form of the body of a create request. The body of
// the contract is one of two kinds. A field of the other kind gives a 422 error
// from the domain check.
type channelCreateBody struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Enabled     *bool    `json:"enabled"`
	MinSeverity string   `json:"minSeverity"`
	NotifyOn    []string `json:"notifyOn"`
	Addresses   []string `json:"addresses"`
	Format      string   `json:"format"`
	URL         *string  `json:"url"`
}

// decodeStrict reads one JSON value into v. A field that the contract does not
// have, and a value with a wrong type, give an error.
func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func triggers(in []string) []domain.Trigger {
	if in == nil {
		return nil
	}
	out := make([]domain.Trigger, 0, len(in))
	for _, s := range in {
		out = append(out, domain.Trigger(s))
	}
	return out
}

func pageParams(size *int32, token *string) (*int, string) {
	var sz *int
	if size != nil {
		v := int(*size)
		sz = &v
	}
	tok := ""
	if token != nil {
		tok = *token
	}
	return sz, tok
}

// NotificationChannelsList implements gen.StrictServerInterface.
func (s *Server) NotificationChannelsList(ctx context.Context, req gen.NotificationChannelsListRequestObject) (gen.NotificationChannelsListResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	res, err := s.d.ListChannels.Execute(ctx, queries.ListChannels{PageSize: size, PageToken: token})
	if err != nil {
		return nil, err
	}
	items := make([]gen.NotificationChannel, 0, len(res.Items))
	for _, c := range res.Items {
		item, err := apimap.Channel(c)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	page := gen.NotificationChannelPage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return gen.NotificationChannelsList200JSONResponse{
		Body:    page,
		Headers: gen.NotificationChannelsList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// NotificationChannelsCreate implements gen.StrictServerInterface.
func (s *Server) NotificationChannelsCreate(ctx context.Context, req gen.NotificationChannelsCreateRequestObject) (gen.NotificationChannelsCreateResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, s.invalidSource(ctx, commands.ActionChannelCreate, "", "")
	}
	raw, err := req.Body.MarshalJSON()
	if err != nil {
		return nil, s.invalidSource(ctx, commands.ActionChannelCreate, "", "")
	}
	var b channelCreateBody
	if err := decodeStrict(raw, &b); err != nil {
		return nil, s.invalidSource(ctx, commands.ActionChannelCreate, "", "")
	}
	in := domain.ChannelInput{
		Name: b.Name, Kind: domain.ChannelKind(b.Kind), Enabled: b.Enabled, MinSeverity: domain.Severity(b.MinSeverity),
		NotifyOn: triggers(b.NotifyOn), Addresses: b.Addresses, Format: domain.WebhookFormat(b.Format),
	}
	if b.URL != nil {
		in.URL = *b.URL
	}
	res, err := s.d.CreateChannel.Execute(ctx, commands.CreateChannel{Principal: p, Input: in})
	if err != nil {
		return nil, err
	}
	body, err := apimap.ChannelWithSecret(res.Channel, res.Secret)
	if err != nil {
		return nil, err
	}
	return gen.NotificationChannelsCreate201JSONResponse{
		Body:    body,
		Headers: gen.NotificationChannelsCreate201ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// NotificationChannelsGet implements gen.StrictServerInterface.
func (s *Server) NotificationChannelsGet(ctx context.Context, req gen.NotificationChannelsGetRequestObject) (gen.NotificationChannelsGetResponseObject, error) {
	c, err := s.d.GetChannel.Execute(ctx, queries.GetChannel{ID: req.Id.String()})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Channel(c)
	if err != nil {
		return nil, err
	}
	return gen.NotificationChannelsGet200JSONResponse{
		Body:    body,
		Headers: gen.NotificationChannelsGet200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// NotificationChannelsUpdate implements gen.StrictServerInterface.
func (s *Server) NotificationChannelsUpdate(ctx context.Context, req gen.NotificationChannelsUpdateRequestObject) (gen.NotificationChannelsUpdateResponseObject, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, s.invalidSource(ctx, commands.ActionChannelUpdate, commands.TargetChannel, req.Id.String())
	}
	b := req.Body
	u := domain.ChannelUpdate{Name: b.Name, Enabled: b.Enabled, URL: b.Url}
	if b.MinSeverity != nil {
		sev := domain.Severity(*b.MinSeverity)
		u.MinSeverity = &sev
	}
	if b.NotifyOn != nil {
		list := make([]domain.Trigger, 0, len(*b.NotifyOn))
		for _, t := range *b.NotifyOn {
			list = append(list, domain.Trigger(t))
		}
		u.NotifyOn = &list
	}
	if b.Addresses != nil {
		list := append([]string{}, *b.Addresses...)
		u.Addresses = &list
	}
	c, err := s.d.UpdateChannel.Execute(ctx, commands.UpdateChannel{Principal: p, ID: req.Id.String(), Update: u})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Channel(c)
	if err != nil {
		return nil, err
	}
	return gen.NotificationChannelsUpdate200JSONResponse{
		Body:    body,
		Headers: gen.NotificationChannelsUpdate200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// NotificationChannelsDelete implements gen.StrictServerInterface.
func (s *Server) NotificationChannelsDelete(ctx context.Context, req gen.NotificationChannelsDeleteRequestObject) (gen.NotificationChannelsDeleteResponseObject, error) {
	if _, err := s.d.DeleteChannel.Execute(ctx, commands.DeleteChannel{ID: req.Id.String()}); err != nil {
		return nil, err
	}
	return gen.NotificationChannelsDelete204Response{
		Headers: gen.NotificationChannelsDelete204ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// NotificationChannelsTest implements gen.StrictServerInterface.
func (s *Server) NotificationChannelsTest(ctx context.Context, req gen.NotificationChannelsTestRequestObject) (gen.NotificationChannelsTestResponseObject, error) {
	n, err := s.d.TestChannel.Execute(ctx, commands.TestChannel{ID: req.Id.String()})
	if err != nil {
		return nil, err
	}
	body, err := apimap.Notification(n)
	if err != nil {
		return nil, err
	}
	return gen.NotificationChannelsTest202JSONResponse{
		Body:    body,
		Headers: gen.NotificationChannelsTest202ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// NotificationChannelsRotateSecret implements gen.StrictServerInterface.
func (s *Server) NotificationChannelsRotateSecret(ctx context.Context, req gen.NotificationChannelsRotateSecretRequestObject) (gen.NotificationChannelsRotateSecretResponseObject, error) {
	res, err := s.d.RotateChannelSecret.Execute(ctx, commands.RotateChannelSecret{ID: req.Id.String()})
	if err != nil {
		return nil, err
	}
	body, err := apimap.ChannelWithSecret(res.Channel, res.Secret)
	if err != nil {
		return nil, err
	}
	return gen.NotificationChannelsRotateSecret200JSONResponse{
		Body:    body,
		Headers: gen.NotificationChannelsRotateSecret200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

func notificationPage(res queries.ListNotificationsResult) (gen.NotificationPage, error) {
	items := make([]gen.Notification, 0, len(res.Items))
	for _, n := range res.Items {
		item, err := apimap.Notification(n)
		if err != nil {
			return gen.NotificationPage{}, err
		}
		items = append(items, item)
	}
	page := gen.NotificationPage{Items: items}
	if res.NextPageToken != "" {
		next := res.NextPageToken
		page.NextPageToken = &next
	}
	return page, nil
}

// NotificationChannelsListNotifications implements gen.StrictServerInterface.
func (s *Server) NotificationChannelsListNotifications(ctx context.Context, req gen.NotificationChannelsListNotificationsRequestObject) (gen.NotificationChannelsListNotificationsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	res, err := s.d.ListNotifications.Execute(ctx, queries.ListNotifications{ChannelID: req.Id.String(), PageSize: size, PageToken: token})
	if err != nil {
		return nil, err
	}
	page, err := notificationPage(res)
	if err != nil {
		return nil, err
	}
	return gen.NotificationChannelsListNotifications200JSONResponse{
		Body:    page,
		Headers: gen.NotificationChannelsListNotifications200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}

// NotificationsList implements gen.StrictServerInterface.
func (s *Server) NotificationsList(ctx context.Context, req gen.NotificationsListRequestObject) (gen.NotificationsListResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	res, err := s.d.ListNotifications.Execute(ctx, queries.ListNotifications{AlertID: req.Id.String(), PageSize: size, PageToken: token})
	if err != nil {
		return nil, err
	}
	page, err := notificationPage(res)
	if err != nil {
		return nil, err
	}
	return gen.NotificationsList200JSONResponse{
		Body:    page,
		Headers: gen.NotificationsList200ResponseHeaders{CacheControl: cacheControl, Pragma: pragma},
	}, nil
}
