// Package urlcheck is the adapter of the webhook URL check on the egress package
// of platform-go.
package urlcheck

import (
	"errors"

	"github.com/techorionai/constellation-platform-go/egress"

	portcheck "github.com/techorionai/constellation-pager/internal/ports/urlcheck"
)

// Checker checks a URL with the address policy of the service.
type Checker struct {
	policy    egress.Policy
	allowHTTP bool
}

var _ portcheck.Checker = (*Checker)(nil)

// New makes the checker.
func New(policy egress.Policy, allowHTTP bool) *Checker {
	return &Checker{policy: policy, allowHTTP: allowHTTP}
}

// Check returns nil, ErrInvalidURL, or ErrAddressRefused.
func (c *Checker) Check(url string) error {
	_, err := egress.CheckURL(url, c.policy, c.allowHTTP)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, egress.ErrAddressRefused):
		return portcheck.ErrAddressRefused
	default:
		return portcheck.ErrInvalidURL
	}
}
