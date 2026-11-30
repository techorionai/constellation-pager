// Package queries holds the use cases that read the pager data. A read writes no
// audit entry.
package queries

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	apperrors "github.com/techorionai/constellation-pager/internal/common/errors"
	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/alertstore"
)

// Page limits. They are the limits of CursorPageParams in the contract.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// Codes of the Problem of a query.
const (
	CodeAlertNotFound    = "alert_not_found"
	CodeInvalidParameter = "invalid_parameter"
	CodeInvalidPageToken = "invalid_page_token"
)

// mapStoreError maps an error of a store.
func mapStoreError(err error) error {
	if errors.Is(err, alertstore.ErrUnavailable) {
		return apperrors.NewUnavailable()
	}
	return err
}

// pageSize checks the page size. A nil size is the default size.
func pageSize(p *int) (int, error) {
	size := DefaultPageSize
	if p != nil {
		size = *p
	}
	if size < 1 || size > MaxPageSize {
		return 0, apperrors.NewBadRequest(CodeInvalidParameter, "The pageSize is not valid.")
	}
	return size, nil
}

// after reads the token of a list. An empty token gives no position.
func after(op string, f filters, token string) (*alertstore.Cursor, error) {
	if token == "" {
		return nil, nil
	}
	p, err := decodePageToken(op, f, token)
	if err != nil {
		return nil, apperrors.NewBadRequest(CodeInvalidPageToken, "The page token is not valid.")
	}
	return &alertstore.Cursor{At: p.At, ID: p.ID}, nil
}

// GetAlert reads one alert.
type GetAlert struct {
	// ID is the ID of the alert, in lower case text form.
	ID string
}

// GetAlertHandler runs GetAlert.
type GetAlertHandler struct{ store alertstore.Store }

// NewGetAlert makes the handler.
func NewGetAlert(s alertstore.Store) *GetAlertHandler { return &GetAlertHandler{store: s} }

// Execute returns the alert, or a 404 error.
func (h *GetAlertHandler) Execute(ctx context.Context, q GetAlert) (domain.Alert, error) {
	a, err := h.store.Get(ctx, q.ID)
	switch {
	case errors.Is(err, alertstore.ErrNotFound):
		return domain.Alert{}, apperrors.NewNotFound(CodeAlertNotFound, "The alert does not exist.")
	case err != nil:
		return domain.Alert{}, mapStoreError(err)
	}
	return a, nil
}

// ListAlerts reads a page of alerts, newest first.
type ListAlerts struct {
	Statuses   []string
	Severities []string
	OriginKind string
	SourceID   string
	App        string
	From       *time.Time
	To         *time.Time
	// PageSize is nil for the default size.
	PageSize *int
	// PageToken is the token of the previous page, or empty.
	PageToken string
}

// ListAlertsResult is a page of alerts. NextPageToken is empty on the last page.
type ListAlertsResult struct {
	Items         []domain.Alert
	NextPageToken string
}

// ListAlertsHandler runs ListAlerts.
type ListAlertsHandler struct{ store alertstore.Store }

// NewListAlerts makes the handler.
func NewListAlerts(s alertstore.Store) *ListAlertsHandler { return &ListAlertsHandler{store: s} }

func invalidParameter(name string) error {
	return apperrors.NewBadRequest(CodeInvalidParameter, "The "+name+" is not valid.")
}

// sortedUnique returns the values in order, with no duplicates.
func sortedUnique(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	j := 0
	for i, v := range out {
		if i == 0 || v != out[i-1] {
			out[j] = v
			j++
		}
	}
	return out[:j]
}

// Execute returns a page. A filter value that is not valid gives a 400 error with
// the code invalid_parameter. A token that is not valid gives a 400 error with the
// code invalid_page_token. The token has the filters of the request.
func (h *ListAlertsHandler) Execute(ctx context.Context, q ListAlerts) (ListAlertsResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListAlertsResult{}, err
	}
	var f alertstore.Filter
	statuses, severities := sortedUnique(q.Statuses), sortedUnique(q.Severities)
	for _, s := range statuses {
		if !domain.Status(s).Valid() {
			return ListAlertsResult{}, invalidParameter("status")
		}
		f.Statuses = append(f.Statuses, domain.Status(s))
	}
	for _, s := range severities {
		if !domain.Severity(s).Valid() {
			return ListAlertsResult{}, invalidParameter("severity")
		}
		f.Severities = append(f.Severities, domain.Severity(s))
	}
	if q.OriginKind != "" {
		if !domain.OriginKind(q.OriginKind).Valid() {
			return ListAlertsResult{}, invalidParameter("originKind")
		}
		f.OriginKind = domain.OriginKind(q.OriginKind)
	}
	if q.SourceID != "" {
		if !domain.ValidUUID(q.SourceID) {
			return ListAlertsResult{}, invalidParameter("sourceId")
		}
		f.SourceID = q.SourceID
	}
	if q.App != "" {
		if !domain.ValidAppKey(q.App) {
			return ListAlertsResult{}, invalidParameter("app")
		}
		f.App = q.App
	}
	if q.From != nil && q.To != nil && !q.From.Before(*q.To) {
		return ListAlertsResult{}, invalidParameter("from")
	}
	f.From, f.To = q.From, q.To
	tf := filters{
		Status: strings.Join(statuses, ","), Severity: strings.Join(severities, ","), OriginKind: q.OriginKind,
		SourceID: q.SourceID, App: q.App,
	}
	if q.From != nil {
		tf.From = q.From.UTC().Format(time.RFC3339Nano)
	}
	if q.To != nil {
		tf.To = q.To.UTC().Format(time.RFC3339Nano)
	}
	cursor, err := after(OpAlertsList, tf, q.PageToken)
	if err != nil {
		return ListAlertsResult{}, err
	}
	items, err := h.store.List(ctx, f, cursor, size+1)
	if err != nil {
		return ListAlertsResult{}, mapStoreError(err)
	}
	res := ListAlertsResult{Items: items}
	if len(items) > size {
		res.Items = items[:size]
		last := res.Items[size-1]
		res.NextPageToken = encodePageToken(OpAlertsList, tf, position{At: last.FirstTriggeredAt, ID: last.ID})
	}
	return res, nil
}

// ListActivities reads a page of the activities of an alert, oldest first.
type ListActivities struct {
	// AlertID is the ID of the alert, in lower case text form.
	AlertID string
	// PageSize is nil for the default size.
	PageSize *int
	// PageToken is the token of the previous page, or empty.
	PageToken string
}

// ListActivitiesResult is a page of activities.
type ListActivitiesResult struct {
	Items         []domain.Activity
	NextPageToken string
}

// ListActivitiesHandler runs ListActivities.
type ListActivitiesHandler struct{ store alertstore.Store }

// NewListActivities makes the handler.
func NewListActivities(s alertstore.Store) *ListActivitiesHandler {
	return &ListActivitiesHandler{store: s}
}

// Execute returns a page, or a 404 error if the alert does not exist. The token
// belongs to one alert.
func (h *ListActivitiesHandler) Execute(ctx context.Context, q ListActivities) (ListActivitiesResult, error) {
	size, err := pageSize(q.PageSize)
	if err != nil {
		return ListActivitiesResult{}, err
	}
	tf := filters{Alert: q.AlertID}
	cursor, err := after(OpActivitiesList, tf, q.PageToken)
	if err != nil {
		return ListActivitiesResult{}, err
	}
	if _, err := h.store.Get(ctx, q.AlertID); err != nil {
		if errors.Is(err, alertstore.ErrNotFound) {
			return ListActivitiesResult{}, apperrors.NewNotFound(CodeAlertNotFound, "The alert does not exist.")
		}
		return ListActivitiesResult{}, mapStoreError(err)
	}
	items, err := h.store.ListActivities(ctx, q.AlertID, cursor, size+1)
	if err != nil {
		return ListActivitiesResult{}, mapStoreError(err)
	}
	res := ListActivitiesResult{Items: items}
	if len(items) > size {
		res.Items = items[:size]
		last := res.Items[size-1]
		res.NextPageToken = encodePageToken(OpActivitiesList, tf, position{At: last.At, ID: last.ID})
	}
	return res, nil
}
