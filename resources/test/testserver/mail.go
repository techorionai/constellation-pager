package testserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth/clientcred"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// The images of the email output. They are the same as in the Compose install of
// constellation-deploy.
const (
	EmailImage   = "ghcr.io/techorionai/constellation-email:0.5.0"
	MailpitImage = "axllent/mailpit:v1.34.0"
)

// PagerFrom is the sender address of the pager service in the tests. The test
// server makes a sender rule of the app pager for it.
const PagerFrom = "pager@example.test"

// startMail starts Mailpit and the email service in the network of the Env. The
// email service sends through Mailpit with no TLS.
func (e *Env) startMail(ctx context.Context) error {
	var err error
	e.Mailpit, err = testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:          MailpitImage,
			ExposedPorts:   []string{"1025/tcp", "8025/tcp"},
			Networks:       []string{e.Network.Name},
			NetworkAliases: map[string][]string{e.Network.Name: {"mailpit"}},
			WaitingFor:     wait.ForHTTP("/livez").WithPort("8025/tcp").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		return fmt.Errorf("mailpit: %w", err)
	}
	host, err := e.Mailpit.Host(ctx)
	if err != nil {
		return err
	}
	port, err := e.Mailpit.MappedPort(ctx, "8025/tcp")
	if err != nil {
		return err
	}
	e.MailpitURL = "http://" + net.JoinHostPort(host, port.Port())

	masterKey := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	e.Email, err = testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:          EmailImage,
			ExposedPorts:   []string{"8080/tcp", "9090/tcp"},
			Networks:       []string{e.Network.Name},
			NetworkAliases: map[string][]string{e.Network.Name: {"email"}},
			Env: map[string]string{ //nolint:gosec // Throwaway passwords of test containers.
				"EMAIL_DATABASE__URL":                         "postgres://email:empass@pg:5432/email?sslmode=disable",
				"EMAIL_DATABASE__NAME":                        "email",
				"EMAIL_DATABASE__MAX_CONNS":                   "14",
				"EMAIL_VALKEY__ADDRESS":                       "vk:6379",
				"EMAIL_VALKEY__PASSWORD":                      vkPassword,
				"EMAIL_VALKEY__KEY_PREFIX":                    "email",
				"EMAIL_CLIENT__ID":                            "email",
				"EMAIL_CLIENT__KEY_ID":                        e.Clients["email"].KeyID,
				"EMAIL_CLIENT__PRIVATE_KEY":                   e.Clients["email"].PEM,
				"EMAIL_CLIENT__ISSUER":                        e.IssuerURL,
				"EMAIL_CLIENT__TOKEN_URL":                     "http://identity:8080/oauth/token",
				"EMAIL_CLIENT__ALLOW_INSECURE_HTTP":           "true",
				"EMAIL_IDENTITY__URL":                         "http://identity:8080",
				"EMAIL_IDENTITY__ALLOW_INSECURE_HTTP":         "true",
				"EMAIL_EVENTS__URL":                           "http://events:8080",
				"EMAIL_EVENTS__ALLOW_INSECURE_HTTP":           "true",
				"EMAIL_AUTH__ISSUER":                          e.IssuerURL,
				"EMAIL_AUTH__JWKS_URL":                        "http://identity:8080/.well-known/jwks.json",
				"EMAIL_AUTH__ALLOW_INSECURE_HTTP":             "true",
				"EMAIL_AUTH__INTROSPECT__ISSUER":              e.IssuerURL,
				"EMAIL_AUTH__INTROSPECT__URL":                 "http://identity:8080/oauth/introspect",
				"EMAIL_AUTH__INTROSPECT__ALLOW_INSECURE_HTTP": "true",
				"EMAIL_PROVIDER":                              "smtp",
				"EMAIL_SMTP__HOST":                            "mailpit",
				"EMAIL_SMTP__PORT":                            "1025",
				"EMAIL_SMTP__TLS":                             "none",
				"EMAIL_SMTP__ALLOW_INSECURE":                  "true",
				"EMAIL_SECRETS__MASTER_KEY":                   masterKey,
				"EMAIL_SECRETS__MASTER_KEY_ID":                "test",
			},
			WaitingFor: wait.ForHTTP("/readyz").WithPort("9090/tcp").WithStartupTimeout(3 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		return fmt.Errorf("email: %w", err)
	}
	host, err = e.Email.Host(ctx)
	if err != nil {
		return err
	}
	port, err = e.Email.MappedPort(ctx, "8080/tcp")
	if err != nil {
		return err
	}
	e.EmailURL = "http://" + net.JoinHostPort(host, port.Port())
	return nil
}

// tokenFor gets a token of a client of the fixture, with no test handle.
func (e *Env) tokenFor(ctx context.Context, id, audience string, scopes ...string) (string, error) {
	src, err := clientcred.New(e.ClientConfig(id))
	if err != nil {
		return "", err
	}
	return src.Token(ctx, audience, scopes...)
}

// EnsureSenderRule makes a sender rule of the app pager for the address in the
// email service. A rule that exists is fine.
func (e *Env) EnsureSenderRule(t testing.TB, address string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	token, err := e.tokenFor(ctx, "admin-svc", "email", "email:sender:write")
	if err != nil {
		t.Fatalf("testserver: token for the email service: %v", err)
	}
	body, _ := json.Marshal(map[string]string{"app": "pager", "kind": "address", "value": address})
	resp := DoURL(t, http.MethodPost, e.EmailURL+"/v1/sender-rules", token, body)
	if resp.Status != http.StatusCreated && resp.Status != http.StatusConflict {
		t.Fatalf("testserver: sender rule: status %d, body %s", resp.Status, resp.Body)
	}
}

// Mail is a message that Mailpit received.
type Mail struct {
	ID      string
	From    string
	To      []string
	Subject string
	Text    string
}

type mailpitAddress struct {
	Address string `json:"Address"`
}

// Mails returns the messages that Mailpit received.
func (e *Env) Mails(t testing.TB) []Mail {
	t.Helper()
	var list struct {
		Messages []struct {
			ID      string           `json:"ID"`
			From    mailpitAddress   `json:"From"`
			To      []mailpitAddress `json:"To"`
			Subject string           `json:"Subject"`
		} `json:"messages"`
	}
	mailpitGet(t, e.MailpitURL+"/api/v1/messages?limit=500", &list)
	out := make([]Mail, 0, len(list.Messages))
	for _, m := range list.Messages {
		mail := Mail{ID: m.ID, From: m.From.Address, Subject: m.Subject}
		for _, a := range m.To {
			mail.To = append(mail.To, a.Address)
		}
		var detail struct {
			Text string `json:"Text"`
		}
		mailpitGet(t, e.MailpitURL+"/api/v1/message/"+m.ID, &detail)
		mail.Text = detail.Text
		out = append(out, mail)
	}
	return out
}

func mailpitGet(t testing.TB, url string, v any) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("testserver: %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(v); err != nil {
		t.Fatalf("testserver: %s: %v", url, err)
	}
}

// WaitMail waits until Mailpit has n messages with the subject, and returns them.
func (e *Env) WaitMail(t testing.TB, subject string, n int, limit time.Duration) []Mail {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		var got []Mail
		for _, m := range e.Mails(t) {
			if m.Subject == subject {
				got = append(got, m)
			}
		}
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("testserver: Mailpit has %d messages with the subject %q after %s, want %d", len(got), subject, limit, n)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
