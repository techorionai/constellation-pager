package domain

import "time"

// NotificationStatus is the status of a notification.
type NotificationStatus string

// The statuses of a notification.
const (
	NotificationPending NotificationStatus = "pending"
	NotificationSending NotificationStatus = "sending"
	NotificationSent    NotificationStatus = "sent"
	NotificationFailed  NotificationStatus = "failed"
)

// FailureCode tells why a notification failed.
type FailureCode string

// The failure codes of the contract.
const (
	FailPermanentRejection FailureCode = "permanent_rejection"
	FailAttemptsExhausted  FailureCode = "attempts_exhausted"
	FailChannelGone        FailureCode = "channel_gone"
	FailChannelDeleted     FailureCode = "channel_deleted"
)

// The values of last_error_kind (plan 003 D7a). A webhook response has the
// value http_<status>.
const (
	KindTimeout            = "timeout"
	KindTLS                = "tls"
	KindConnection         = "connection"
	KindAddressRefused     = "address_refused"
	KindURLRefused         = "url_refused"
	KindSenderNotAllowed   = "sender_not_allowed"
	KindInvalid            = "invalid"
	KindDenied             = "denied"
	KindRejected           = "rejected"
	KindKeyReused          = "idempotency_key_reused"
	KindInProgress         = "idempotency_in_progress"
	KindUnavailable        = "unavailable"
	KindSecretUnreadable   = "secret_unreadable"
	KindMessageUnavailable = "message_unavailable"
)

// Notification is one send of one alert change to one channel.
type Notification struct {
	ID string
	// AlertID is empty for a test notification.
	AlertID       string
	ChannelID     string
	Trigger       Trigger
	Status        NotificationStatus
	Attempts      int
	NextAttemptAt time.Time
	LeaseUntil    *time.Time
	FailureCode   FailureCode
	LastErrorKind string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	SentAt        *time.Time
}

// ClaimedNotification is a notification that a worker claimed, with its channel
// and its alert. Channel is nil if the channel does not exist. Alert is nil for a
// test notification.
type ClaimedNotification struct {
	Notification Notification
	Channel      *Channel
	Alert        *Alert
}

// SendOutcome is the class of the result of one send.
type SendOutcome string

// The outcomes of a send.
const (
	// OutcomeSent means that the receiver accepted the notification.
	OutcomeSent SendOutcome = "sent"
	// OutcomeRetry means that a later attempt can work.
	OutcomeRetry SendOutcome = "retry"
	// OutcomePermanent means that the receiver refused the notification and a
	// retry cannot help.
	OutcomePermanent SendOutcome = "permanent"
	// OutcomeGone means that the receiver answered 410.
	OutcomeGone SendOutcome = "gone"
	// OutcomeCanceled means that the context of the sender ended. The worker does
	// not count the attempt.
	OutcomeCanceled SendOutcome = "canceled"
)

// SendResult is the result of one send. ErrorKind has no URL, no address, and no
// text of the receiver.
type SendResult struct {
	Outcome   SendOutcome
	ErrorKind string
	// RetryAfter is the wait time that the receiver asked for. Zero means that the
	// worker uses its backoff.
	RetryAfter time.Duration
}
