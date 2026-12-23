// Package monitor runs scheduled LQL checks and tells people when their state changes.
package monitor

import "time"

const (
	StatePending = "pending" // not checked yet
	StateOK      = "ok"
	StateFiring  = "firing"
	StateError   = "error" // the check itself failed
)

type Notify struct {
	Emails  []string `json:"emails"`            // verified addresses of org members
	Webhook string   `json:"webhook,omitempty"` // https URL
	Repeat  bool     `json:"repeat"`            // tell again every 24 h while it keeps firing
}

type Monitor struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Query         string     `json:"query"`
	Window        string     `json:"window"`   // time range each check looks at, like "5m"
	Interval      string     `json:"interval"` // time between checks, at least "1m"
	Op            string     `json:"op"`       // > >= < <= ==
	Threshold     float64    `json:"threshold"`
	Notify        Notify     `json:"notify"`
	Enabled       bool       `json:"enabled"`
	State         string     `json:"state"` // ok|firing|error|pending
	LastValue     *float64   `json:"last_value"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
	LastError     string     `json:"last_error,omitempty"`
	StateSince    *time.Time `json:"state_since"`
	CreatedAt     time.Time  `json:"created_at"`
	// WebhookSecret verifies X-Lens-Signature. Only shown to callers with the manage scope.
	WebhookSecret string `json:"webhook_secret,omitempty"`

	OrgID   string `json:"-"`
	Dataset string `json:"-"` // name of the dataset the query reads
}

type Input struct {
	Name      string  `json:"name"`
	Query     string  `json:"query"`
	Window    string  `json:"window,omitempty"`   // default "5m"
	Interval  string  `json:"interval,omitempty"` // default "1m"
	Op        string  `json:"op,omitempty"`       // default ">"
	Threshold float64 `json:"threshold"`
	Notify    Notify  `json:"notify"`
	Enabled   *bool   `json:"enabled,omitempty"` // default true
}

type Patch struct {
	Name      *string  `json:"name,omitempty"`
	Query     *string  `json:"query,omitempty"`
	Window    *string  `json:"window,omitempty"`
	Interval  *string  `json:"interval,omitempty"`
	Op        *string  `json:"op,omitempty"`
	Threshold *float64 `json:"threshold,omitempty"`
	Notify    *Notify  `json:"notify,omitempty"`
	Enabled   *bool    `json:"enabled,omitempty"`
}

// Check is one entry of a monitor's history.
type Check struct {
	Time     time.Time `json:"time"`
	State    string    `json:"state"`
	Value    *float64  `json:"value"`
	Error    string    `json:"error,omitempty"`
	Notified bool      `json:"notified"`
}

type TestResult struct {
	Value     *float64 `json:"value"`
	Threshold float64  `json:"threshold"`
	Op        string   `json:"op"`
	State     string   `json:"state"` // ok|firing|error
	Error     string   `json:"error,omitempty"`
	Warnings  []string `json:"warnings,omitempty"` // such as a field name that no event has
}
