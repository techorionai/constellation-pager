//go:build integration

package services_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/techorionai/constellation-pager/resources/test/testserver"
)

// I1 (plan 002): the admin creates a source, gets it, lists it, updates it, rotates
// the token, and deletes it. A second create with the same name gives 409. Each
// change writes one audit entry with no token.
func TestI1_AlertSources(t *testing.T) {
	srv := started(t)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	admin := adminToken(t)

	resp := srv.Do(t, http.MethodPost, sourcesPath, admin, jsonBody(t, map[string]any{"name": "grafana", "kind": "grafana", "description": "Main Grafana"}))
	if resp.Status != http.StatusCreated || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("create: status = %d, body = %s", resp.Status, resp.Body)
	}
	var created sourceWithToken
	resp.JSON(t, &created)
	src := created.Source
	if len(created.Token) != 47 || !strings.HasPrefix(created.Token, "pgi_") || src.TokenHint != created.Token[43:] ||
		src.DefaultSeverity != "critical" || src.Name != "grafana" || src.Kind != "grafana" || src.Description != "Main Grafana" {
		t.Fatalf("created = %+v", created)
	}

	// The get and the list have no token.
	resp = srv.Do(t, http.MethodGet, sourcesPath+"/"+src.ID, viewerToken(t), nil)
	if resp.Status != http.StatusOK || strings.Contains(string(resp.Body), created.Token) || strings.Contains(string(resp.Body), `"token"`) {
		t.Fatalf("get: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = srv.Do(t, http.MethodGet, sourcesPath, viewerToken(t), nil)
	var page struct {
		Items []sourceJSON `json:"items"`
	}
	resp.JSON(t, &page)
	if resp.Status != http.StatusOK || len(page.Items) != 1 || page.Items[0].ID != src.ID || strings.Contains(string(resp.Body), created.Token) {
		t.Fatalf("list: status = %d, body = %s", resp.Status, resp.Body)
	}

	// A second create with the same name.
	resp = srv.Do(t, http.MethodPost, sourcesPath, admin, jsonBody(t, map[string]any{"name": "grafana", "kind": "grafana"}))
	if resp.Status != http.StatusConflict || resp.Code(t) != "alert_source_name_taken" {
		t.Fatalf("same name: status = %d, body = %s", resp.Status, resp.Body)
	}

	// Update: a field, no field, a name that exists, a bad name.
	resp = srv.Do(t, http.MethodPatch, sourcesPath+"/"+src.ID, admin, jsonBody(t, map[string]any{"defaultSeverity": "warning", "description": "Changed"}))
	var updated sourceJSON
	resp.JSON(t, &updated)
	if resp.Status != http.StatusOK || updated.DefaultSeverity != "warning" || updated.Description != "Changed" || updated.Name != "grafana" {
		t.Fatalf("update: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = srv.Do(t, http.MethodPatch, sourcesPath+"/"+src.ID, admin, jsonBody(t, map[string]any{}))
	if resp.Status != http.StatusBadRequest || resp.Code(t) != "empty_update" {
		t.Fatalf("empty update: status = %d, body = %s", resp.Status, resp.Body)
	}
	other := createSource(t, srv, "other")
	resp = srv.Do(t, http.MethodPatch, sourcesPath+"/"+other.Source.ID, admin, jsonBody(t, map[string]any{"name": "grafana"}))
	if resp.Status != http.StatusConflict || resp.Code(t) != "alert_source_name_taken" {
		t.Fatalf("update to a name that exists: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = srv.Do(t, http.MethodPost, sourcesPath, admin, jsonBody(t, map[string]any{"name": "Bad", "kind": "grafana"}))
	p := problemOf(t, resp)
	if resp.Status != http.StatusUnprocessableEntity || p.Code != "validation_failed" || len(p.Errors) != 1 || p.Errors[0].Field != "/name" {
		t.Fatalf("bad name: status = %d, body = %s", resp.Status, resp.Body)
	}
	if resp := srv.Do(t, http.MethodGet, sourcesPath+"/"+uuid.NewString(), viewerToken(t), nil); resp.Status != http.StatusNotFound || resp.Code(t) != "alert_source_not_found" {
		t.Fatalf("get of an unknown source: status = %d, body = %s", resp.Status, resp.Body)
	}

	// Rotate: the token changes, the old token is the previous token for 24 hours.
	resp = srv.Do(t, http.MethodPost, sourcesPath+"/"+src.ID+"/rotate-token", admin, nil)
	var rotated sourceWithToken
	resp.JSON(t, &rotated)
	if resp.Status != http.StatusOK || rotated.Token == created.Token || len(rotated.Token) != 47 || rotated.Source.PreviousTokenExpiresAt == "" ||
		rotated.Source.TokenHint != rotated.Token[43:] {
		t.Fatalf("rotate: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = srv.Do(t, http.MethodPost, sourcesPath+"/"+src.ID+"/rotate-token", admin, jsonBody(t, map[string]any{"gracePeriodSeconds": 86401}))
	if resp.Status != http.StatusUnprocessableEntity || resp.Code(t) != "validation_failed" {
		t.Fatalf("rotate with 86401: status = %d, body = %s", resp.Status, resp.Body)
	}
	resp = srv.Do(t, http.MethodPost, sourcesPath+"/"+src.ID+"/rotate-token", admin, jsonBody(t, map[string]any{"gracePeriodSeconds": 0}))
	var immediate sourceWithToken
	resp.JSON(t, &immediate)
	if resp.Status != http.StatusOK || immediate.Source.PreviousTokenExpiresAt != "" || immediate.Token == rotated.Token {
		t.Fatalf("rotate with 0: status = %d, body = %s", resp.Status, resp.Body)
	}
	rotated = immediate

	// Delete.
	if resp := srv.Do(t, http.MethodDelete, sourcesPath+"/"+src.ID, admin, nil); resp.Status != http.StatusNoContent {
		t.Fatalf("delete: status = %d, body = %s", resp.Status, resp.Body)
	}
	if resp := srv.Do(t, http.MethodDelete, sourcesPath+"/"+src.ID, admin, nil); resp.Status != http.StatusNotFound || resp.Code(t) != "alert_source_not_found" {
		t.Fatalf("second delete: status = %d, body = %s", resp.Status, resp.Body)
	}

	// create, update, create (other), rotate, rotate, delete: 6 changes with a
	// success result, and 2 refusals (the bad name and the 86401 rotation).
	entries := audits.WaitEvents(8)
	success := auditWith(t, entries, "", "success")
	if len(success) != 6 {
		t.Fatalf("%d audit entries with success, want 6: %+v", len(success), success)
	}
	want := []string{
		"pager:alert_source:create", "pager:alert_source:update", "pager:alert_source:create",
		"pager:alert_source:rotate_token", "pager:alert_source:rotate_token", "pager:alert_source:delete",
	}
	for i, e := range success {
		if e.Entry.Action != want[i] || e.Entry.Target == nil || e.Entry.Target.Type != "alert_source" {
			t.Errorf("entry %d = %+v, want %s", i, e.Entry, want[i])
		}
	}
	if len(auditWith(t, entries, "", "invalid")) != 2 {
		t.Errorf("the refused requests wrote %d invalid entries, want 2", len(auditWith(t, entries, "", "invalid")))
	}
	for _, tok := range []string{created.Token, rotated.Token} {
		if raw := string(jsonBody(t, entries)); strings.Contains(raw, tok) || strings.Contains(raw, tok[4:]) {
			t.Error("an audit entry has a token")
		}
	}
}

// I10 (plan 002), the source part: a reader cannot write, and a viewer can read.
// A denied write writes a denied audit entry with the source action.
func TestI1_SourceAuthorization(t *testing.T) {
	srv := started(t)
	audits := env.NewStreamReader(t, testserver.AuditStream)
	created := createSource(t, srv, "grafana")
	audits.WaitEvents(1)
	denied := env.NewStreamReader(t, testserver.AuditStream)

	viewer := viewerToken(t)
	if resp := srv.Do(t, http.MethodPatch, sourcesPath+"/"+created.Source.ID, viewer, jsonBody(t, map[string]any{"name": "x"})); resp.Status != http.StatusForbidden {
		t.Fatalf("viewer update: status = %d", resp.Status)
	}
	if resp := srv.Do(t, http.MethodPost, sourcesPath, "", jsonBody(t, map[string]any{"name": "x", "kind": "grafana"})); resp.Status != http.StatusUnauthorized {
		t.Fatalf("create with no token: status = %d", resp.Status)
	}
	if resp := srv.Do(t, http.MethodGet, sourcesPath, reporterToken(t), nil); resp.Status != http.StatusForbidden {
		t.Fatalf("reporter list: status = %d", resp.Status)
	}
	entries := auditWith(t, denied.WaitEvents(1), "", "denied")
	if len(entries) != 1 || entries[0].Entry.Action != "pager:alert_source:update" {
		t.Fatalf("denied entries = %+v", entries)
	}
}

// The list pages with a page token. A token of the alert list gives 400.
func TestI1_SourcePages(t *testing.T) {
	srv := started(t)
	for _, n := range []string{"a-one", "b-two", "c-three"} {
		createSource(t, srv, n)
	}
	viewer := viewerToken(t)
	var seen []string
	token := ""
	for range 3 {
		q := url.Values{"pageSize": {"2"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		resp := srv.Do(t, http.MethodGet, sourcesPath+"?"+q.Encode(), viewer, nil)
		var page struct {
			Items         []sourceJSON `json:"items"`
			NextPageToken string       `json:"nextPageToken"`
		}
		resp.JSON(t, &page)
		if resp.Status != http.StatusOK {
			t.Fatalf("page: status = %d, body = %s", resp.Status, resp.Body)
		}
		for _, s := range page.Items {
			seen = append(seen, s.Name)
		}
		if token = page.NextPageToken; token == "" {
			break
		}
	}
	if strings.Join(seen, ",") != "c-three,b-two,a-one" {
		t.Fatalf("the pages have %v, want the newest first", seen)
	}
	// A token of the alert list does not work for the source list.
	mustIntake(t, srv, reporterToken(t), triggerBody("page-token"), "created")
	resp := srv.Do(t, http.MethodGet, alertsPath+"?pageSize=1", viewer, nil)
	var alerts alertPage
	resp.JSON(t, &alerts)
	if alerts.NextPageToken != "" {
		resp = srv.Do(t, http.MethodGet, sourcesPath+"?pageToken="+alerts.NextPageToken, viewer, nil)
		if resp.Status != http.StatusBadRequest || resp.Code(t) != "invalid_page_token" {
			t.Fatalf("token of another list: status = %d, body = %s", resp.Status, resp.Body)
		}
	}
	if resp := srv.Do(t, http.MethodGet, sourcesPath+"?pageToken=bad", viewer, nil); resp.Status != http.StatusBadRequest || resp.Code(t) != "invalid_page_token" {
		t.Fatalf("bad token: status = %d, body = %s", resp.Status, resp.Body)
	}
}

// R2 (review 005): a token hash that 2 sources have gives no match. The intake
// refuses the token with 401. The token of the other source still works.
func TestR2_TokenOfTwoSources(t *testing.T) {
	srv := started(t)
	a := createSource(t, srv, "source-a")
	b := createSource(t, srv, "source-b")
	payload := readGrafana(t, "firing.json")
	if resp := grafana(t, srv, a.Token, payload); resp.Status != http.StatusNoContent {
		t.Fatalf("token of A before the change: status = %d, body = %s", resp.Status, resp.Body)
	}
	// Force the state that the API and the import must not make: the previous
	// token hash of B is the current token hash of A.
	if _, err := srv.Pool(t).Exec(context.Background(), `
		UPDATE alert_sources SET previous_token_hash = (SELECT token_hash FROM alert_sources WHERE id = $1::uuid),
			previous_token_expires_at = now() + interval '1 hour'
		WHERE id = $2::uuid`, a.Source.ID, b.Source.ID); err != nil {
		t.Fatal(err)
	}
	resp := grafana(t, srv, a.Token, payload)
	if resp.Status != http.StatusUnauthorized || resp.Code(t) != "invalid_intake_token" {
		t.Fatalf("token of 2 sources: status = %d, body = %s", resp.Status, resp.Body)
	}
	if resp := grafana(t, srv, b.Token, payload); resp.Status != http.StatusNoContent {
		t.Fatalf("token of B: status = %d, body = %s", resp.Status, resp.Body)
	}
}
