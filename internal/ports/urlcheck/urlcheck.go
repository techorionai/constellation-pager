// Package urlcheck is the port of the check of a webhook URL.
package urlcheck

import "errors"

// Errors of the check.
var (
	// ErrInvalidURL means that the URL has a form that is not valid: the scheme,
	// the user info, the fragment, the length, or the host form.
	ErrInvalidURL = errors.New("the webhook URL is not valid")
	// ErrAddressRefused means that the address rules refuse the address of the URL.
	ErrAddressRefused = errors.New("the address of the webhook URL is refused")
)

// Checker checks a webhook URL against the address rules of the service.
type Checker interface {
	// Check returns nil, ErrInvalidURL, or ErrAddressRefused.
	Check(url string) error
}
