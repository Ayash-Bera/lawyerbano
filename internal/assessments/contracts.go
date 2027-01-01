package assessments

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

var (
	ErrValidation   = checkout.ErrValidation
	ErrConflict     = checkout.ErrConflict
	ErrNotFound     = checkout.ErrNotFound
	ErrUnavailable  = checkout.ErrUnavailable
	ErrLimit        = errors.New("assessment attempt limit")
	ErrRateLimited  = errors.New("assessment rate limit")
	ErrAccess       = errors.New("assessment paid access required")
	ErrLegacy       = errors.New("legacy assessment attempt")
	ErrStartAborted = errors.New("assessment start aborted")
)

type Option struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}
type Question struct {
	ID      string   `json:"id"`
	Prompt  string   `json:"prompt"`
	Options []Option `json:"options"`
}
type KeyedQuestion struct {
	Question
	CorrectOptionID string `json:"correct_option_id"`
	TopicID         string `json:"topic_id,omitempty"`
	ReviewStatus    string `json:"review_status,omitempty"`
}
type Bank struct {
	ID        string          `json:"id"`
	SubjectID string          `json:"subject_id"`
	Version   int             `json:"version"`
	Questions []KeyedQuestion `json:"questions"`
}
type Offer struct {
	ID                 string      `json:"id"`
	SubjectID          string      `json:"subject_id"`
	Version            int         `json:"version"`
	Title              string      `json:"title"`
	Summary            string      `json:"summary"`
	BankID             string      `json:"bank_id"`
	QuestionCount      int         `json:"question_count"`
	DurationSeconds    int         `json:"duration_seconds"`
	PassPercent        int         `json:"pass_percent"`
	MaxAttempts        int         `json:"max_attempts"`
	RetakeDelaySeconds int         `json:"retake_delay_seconds"`
	Terms              string      `json:"terms"`
	Nonproduction      bool        `json:"nonproduction"`
	Quiz               *QuizPolicy `json:"quiz,omitempty"`
}
type Item struct {
	OfferID     string `json:"offer_id"`
	Title       string `json:"title"`
	AmountPaise int64  `json:"amount_paise"`
}
type Choice struct {
	ID            string      `json:"id"`
	Version       int         `json:"version"`
	Title         string      `json:"title"`
	Kind          string      `json:"kind"`
	Currency      string      `json:"currency"`
	TotalPaise    int64       `json:"total_paise"`
	Items         []Item      `json:"items"`
	Terms         string      `json:"terms"`
	Nonproduction bool        `json:"nonproduction"`
	Commercial    *Commercial `json:"commercial,omitempty"`
}
type Draft struct {
	Bank   *Bank   `json:"bank,omitempty"`
	Offer  *Offer  `json:"offer,omitempty"`
	Choice *Choice `json:"choice,omitempty"`
}
type Publication struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	ApprovalRef string `json:"approval_ref"`
	Published   bool   `json:"published"`
}
type Start struct {
	OfferID string `json:"offer_id"`
	Name    string `json:"name"`
	Profile string `json:"profile,omitempty"`
}
type Answer struct {
	QuestionID string `json:"question_id"`
	OptionID   string `json:"option_id"`
}
type Save struct {
	Revision int64    `json:"revision"`
	Answers  []Answer `json:"answers"`
}
type Submit struct {
	Revision int64 `json:"revision"`
}
type Result struct {
	Score  int  `json:"score"`
	Total  int  `json:"total"`
	Passed bool `json:"passed"`
}
type Attempt struct {
	ID         string     `json:"id"`
	OfferID    string     `json:"offer_id"`
	Name       string     `json:"name"`
	Profile    string     `json:"profile,omitempty"`
	Status     string     `json:"status"`
	Revision   int64      `json:"revision"`
	Questions  []Question `json:"questions"`
	Answers    []Answer   `json:"answers"`
	StartedAt  time.Time  `json:"started_at"`
	DeadlineAt time.Time  `json:"deadline_at"`
	ServerNow  time.Time  `json:"server_now"`
	Result     *Result    `json:"result"`
	Bound      bool       `json:"bound"`
}
type CreateOrder struct {
	ChoiceID      string `json:"choice_id"`
	AttemptID     string `json:"attempt_id,omitempty"`
	AcceptTerms   bool   `json:"accept_terms"`
	CustomerPhone string `json:"customer_phone,omitempty"`
}
type Order struct {
	ID           string                       `json:"id"`
	Choice       Choice                       `json:"choice"`
	Status       string                       `json:"status"`
	PaymentState string                       `json:"payment_state"`
	CreatedAt    time.Time                    `json:"created_at"`
	ExpiresAt    time.Time                    `json:"expires_at"`
	ServerNow    time.Time                    `json:"server_now"`
	Checkout     *checkout.CheckoutParameters `json:"checkout"`
}
type PaymentWork struct {
	Order                                                   Order
	AccountID, Receipt, Merchant, ProviderOrderID, Dispatch string
	Epoch                                                   int64
	Binding                                                 *payments.GatewayBinding
	Customer                                                *payments.Customer
}
type Entitlement struct {
	OfferID       string  `json:"offer_id"`
	Title         string  `json:"title"`
	OrderID       string  `json:"order_id"`
	State         string  `json:"state"`
	Passed        bool    `json:"passed"`
	CertificateID *string `json:"certificate_id"`
	AttemptID     *string `json:"attempt_id"`
}
type Certificate struct {
	ID                string    `json:"id"`
	OfferID           string    `json:"offer_id"`
	Title             string    `json:"title"`
	Name              string    `json:"name,omitempty"`
	IssuedAt          time.Time `json:"issued_at"`
	Status            string    `json:"status"`
	VerificationPath  string    `json:"verification_path"`
	AssessmentTitle   string    `json:"assessment_title,omitempty"`
	CertificateNumber string    `json:"certificate_number,omitempty"`
	Result            *Result   `json:"result,omitempty"`
}
type Revocation struct {
	Reason string `json:"reason"`
}
type Catalogue interface {
	Offers(context.Context) ([]Offer, error)
}
type Repository interface {
	Catalogue
	Offer(context.Context, string) (Offer, error)
	PurchasedOffer(context.Context, identity.Session, string) (Offer, error)
	Choices(context.Context, string) ([]Choice, error)
	Draft(context.Context, identity.Session, string, Draft) error
	Publish(context.Context, identity.Session, string, Publication) error
	Start(context.Context, identity.Session, string, Start) (Attempt, error)
	Attempt(context.Context, identity.Session, string) (Attempt, error)
	Save(context.Context, identity.Session, string, Save) (Attempt, error)
	Submit(context.Context, identity.Session, string, Submit) (Attempt, error)
	Bind(context.Context, identity.Session, string, string) (Attempt, error)
	Prepare(context.Context, identity.Session, string, CreateOrder) (Order, error)
	Order(context.Context, identity.Session, string) (Order, error)
	Orders(context.Context, identity.Session) ([]Order, error)
	Work(context.Context, string) (PaymentWork, error)
	Claim(context.Context, identity.Session, string) (PaymentWork, bool, error)
	AuthorizePayment(context.Context, identity.Session, string) (PaymentWork, error)
	ReleaseUnsent(context.Context, string) error
	Associate(context.Context, string, payments.ProviderOrder) error
	Observe(context.Context, string, payments.VerifiedObservation) error
	Entitlements(context.Context, identity.Session) ([]Entitlement, error)
	Issue(context.Context, identity.Session, string, string) (Certificate, error)
	Certificates(context.Context, identity.Session) ([]Certificate, error)
	Certificate(context.Context, identity.Session, string) (Certificate, error)
	PublicCertificate(context.Context, string) (Certificate, error)
	Revoke(context.Context, identity.Session, string, string, Revocation) error
}
