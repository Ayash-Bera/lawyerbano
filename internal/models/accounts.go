package models

import "time"

type Scope struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
type Permission struct {
	Action string `json:"action"`
	Scope  Scope  `json:"scope"`
}
type Account struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Email           string    `json:"email"`
	Phone           string    `json:"phone"`
	Role            string    `json:"role"`
	Blocked         bool      `json:"blocked"`
	EmailVerified   bool      `json:"email_verified"`
	PhoneVerified   bool      `json:"phone_verified"`
	ProfileComplete bool      `json:"profile_complete"`
	CreatedAt       time.Time `json:"created_at"`
	Revision        uint64    `json:"revision"`
}
type Grant struct {
	ID        string     `json:"id"`
	Action    string     `json:"action"`
	Scope     Scope      `json:"scope"`
	StartsAt  time.Time  `json:"starts_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}
type Permissions struct {
	AccountID string  `json:"account_id"`
	Role      string  `json:"role"`
	Revision  uint64  `json:"revision"`
	Grants    []Grant `json:"grants"`
}
type StaffQuery struct {
	Limit          int
	After, Q, Role string
}
type AccountPage struct {
	Accounts   []Account `json:"accounts"`
	NextCursor *string   `json:"next_cursor"`
}
type Lead struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Phone       string    `json:"phone"`
	Email       string    `json:"email"`
	Message     string    `json:"message"`
	CourseID    *string   `json:"course_id"`
	CourseTitle *string   `json:"course_title"`
	CreatedAt   time.Time `json:"created_at"`
}
type LeadPage struct {
	Leads      []Lead  `json:"leads"`
	NextCursor *string `json:"next_cursor"`
}
type SecurityChange struct {
	OperationID      string     `json:"-"`
	TargetID         string     `json:"-"`
	Kind             string     `json:"-"`
	GrantID          string     `json:"-"`
	ExpectedRevision uint64     `json:"expected_revision"`
	Reason           string     `json:"reason"`
	Role             string     `json:"role"`
	Blocked          bool       `json:"blocked"`
	Action           string     `json:"action"`
	Scope            Scope      `json:"scope"`
	StartsAt         *time.Time `json:"starts_at"`
	ExpiresAt        *time.Time `json:"expires_at"`
	Name             string     `json:"name"`
	Phone            string     `json:"phone"`
}
type OperationStatus struct {
	OperationID  string `json:"operation_id"`
	Status       string `json:"status"`
	AccountID    string `json:"account_id,omitempty"`
	Revision     uint64 `json:"revision,omitempty"`
	Error        string `json:"error,omitempty"`
	ResourceType string `json:"resource_type,omitempty"`
	ResourceID   string `json:"resource_id,omitempty"`
}
