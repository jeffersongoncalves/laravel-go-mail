package laravelmail

import (
	"context"
	"strings"
	"time"
	"uuid"

	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"
)

// MailStatus is mail_logs.status.
type MailStatus string

const (
	StatusPending    MailStatus = "pending"
	StatusSent       MailStatus = "sent"
	StatusDelivered  MailStatus = "delivered"
	StatusBounced    MailStatus = "bounced"
	StatusComplained MailStatus = "complained"
	StatusFailed     MailStatus = "failed"
)

// SuppressionReason is mail_suppressions.reason.
type SuppressionReason string

const (
	ReasonHardBounce SuppressionReason = "hard_bounce"
	ReasonComplaint  SuppressionReason = "complaint"
	ReasonManual     SuppressionReason = "manual"
)

// EventType is mail_tracking_events.type.
type EventType string

const (
	EventDelivered  EventType = "delivered"
	EventBounced    EventType = "bounced"
	EventOpened     EventType = "opened"
	EventClicked    EventType = "clicked"
	EventComplained EventType = "complained"
	EventDeferred   EventType = "deferred"
)

// TrackingProvider is mail_tracking_events.provider.
type TrackingProvider string

const (
	ProviderSES      TrackingProvider = "ses"
	ProviderSendGrid TrackingProvider = "sendgrid"
	ProviderPostmark TrackingProvider = "postmark"
	ProviderMailgun  TrackingProvider = "mailgun"
	ProviderResend   TrackingProvider = "resend"
	ProviderPixel    TrackingProvider = "pixel"
)

// MailAddress is one address of from/to/cc/bcc/reply_to, stored as {"email": .., "name": ..}.
type MailAddress struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

// LoggedAttachment is an attachment recorded on a log: name, type, size and, when files are
// stored, disk/path.
type LoggedAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int    `json:"size"`
	Path        string `json:"path,omitempty"`
	Disk        string `json:"disk,omitempty"`
}

// TemplateVariable is {"name": "user", "type": "string", "example": "Ann"}.
type TemplateVariable struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Example any    `json:"example"`
}

// Addresses is a JSON address list column.
type Addresses = *db.JSON[[]MailAddress]

// MailLog is a sent email (mail_logs).
type MailLog struct {
	ID                uuid.UUID                    `json:"id"`
	Mailer            *string                      `json:"mailer"`
	Subject           *string                      `json:"subject"`
	From              Addresses                    `json:"from"`
	To                Addresses                    `json:"to"`
	CC                Addresses                    `json:"cc" db:"cc"`
	BCC               Addresses                    `json:"bcc" db:"bcc"`
	ReplyTo           Addresses                    `json:"reply_to"`
	HTMLBody          *string                      `json:"html_body" db:"html_body"`
	TextBody          *string                      `json:"text_body"`
	Headers           *db.JSON[map[string]string]  `json:"headers"`
	Attachments       *db.JSON[[]LoggedAttachment] `json:"attachments"`
	Metadata          *db.JSON[map[string]any]     `json:"metadata"`
	Tags              *db.JSON[[]string]           `json:"tags"` // campaign tags (CampaignsEnabled)
	Status            MailStatus                   `json:"status" db:",default"`
	ProviderMessageID *string                      `json:"provider_message_id"`
	MailableType      *string                      `json:"mailable_type"`
	MailableID        *uuid.UUID                   `json:"mailable_id"`
	MailTemplateID    *uuid.UUID                   `json:"mail_template_id"`
	TenantID          *string                      `json:"tenant_id"`
	CreatedAt         time.Time                    `json:"created_at"`
	UpdatedAt         time.Time                    `json:"updated_at"`
}

func (MailLog) TableName() string { return "mail_logs" }

func first[T any](ctx context.Context, q *model.Builder[T]) (*T, error) {
	m, err := q.First(ctx)
	if db.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func find[T any](ctx context.Context, id uuid.UUID) (*T, error) {
	return first(ctx, model.Query[T]().WhereEq("id", id))
}

// FindByProviderMessageID returns the log with this provider message id, also tried as <id>.
func FindByProviderMessageID(ctx context.Context, id string) (*MailLog, error) {
	return findLog(ctx, id, "<"+id+">")
}

func findLog(ctx context.Context, id, wrapped string) (*MailLog, error) {
	if log, err := first(ctx, model.Query[MailLog]().WhereEq("provider_message_id", id)); log != nil || err != nil {
		return log, err
	}
	return first(ctx, model.Query[MailLog]().WhereEq("provider_message_id", wrapped))
}

// LogsFor returns the logs of one model (PHP HasMailLogs::mailLogs()), newest first.
func LogsFor(ctx context.Context, mailableType string, id uuid.UUID) ([]MailLog, error) {
	return model.Query[MailLog]().WhereEq("mailable_type", mailableType).WhereEq("mailable_id", id).
		Latest("created_at").Get(ctx)
}

// Template returns the template the email was rendered from, nil without one.
func (l *MailLog) Template(ctx context.Context) (*MailTemplate, error) {
	if l.MailTemplateID == nil {
		return nil, nil
	}
	return find[MailTemplate](ctx, *l.MailTemplateID)
}

// TrackingEvents returns its tracking events, oldest first.
func (l *MailLog) TrackingEvents(ctx context.Context) ([]MailTrackingEvent, error) {
	return model.Query[MailTrackingEvent]().WhereEq("mail_log_id", l.ID).OrderBy("created_at").OrderBy("id").Get(ctx)
}

// Meta returns a metadata value, nil when missing.
func (l *MailLog) Meta(key string) any {
	if l.Metadata == nil {
		return nil
	}
	return l.Metadata.V[key]
}

// PreviewURL is the signed (unless PreviewSignedURLs is off) preview URL, "" when previews are off.
func (l *MailLog) PreviewURL(ctx context.Context) (string, error) {
	return previewURL(ctx, "laravel-mail.preview.mail-log", l.ID)
}

// MailTemplate is a translatable template (mail_templates); creating it or changing its content
// records a version.
type MailTemplate struct {
	ID            uuid.UUID                    `json:"id"`
	Key           string                       `json:"key"`
	Name          string                       `json:"name"`
	MailableClass *string                      `json:"mailable_class"`
	Subject       Translations                 `json:"subject"`
	HTMLBody      Translations                 `json:"html_body" db:"html_body"`
	TextBody      *Translations                `json:"text_body"`
	Variables     *db.JSON[[]TemplateVariable] `json:"variables"`
	Layout        *string                      `json:"layout"` // a layout with {!! $slot !!} where the body goes
	TenantID      *string                      `json:"tenant_id"`
	IsActive      *bool                        `json:"is_active" db:",default"` // nil on create = true
	CreatedAt     time.Time                    `json:"created_at"`
	UpdatedAt     time.Time                    `json:"updated_at"`
}

func (MailTemplate) TableName() string { return "mail_templates" }

// Active reports is_active (true when unset).
func (t *MailTemplate) Active() bool { return t.IsActive == nil || *t.IsActive }

// FindActiveTemplate returns the active template with this key, nil when none.
func FindActiveTemplate(ctx context.Context, key string) (*MailTemplate, error) {
	return first(ctx, model.Query[MailTemplate]().WhereEq("key", key).WhereEq("is_active", true))
}

func (t *MailTemplate) translate(ctx context.Context, tr Translations, locale string) string {
	if locale == "" {
		locale = settings(ctx).Locale
	}
	return tr.Translate(ctx, locale)
}

// SubjectFor is the subject in locale ("" = APP_LOCALE), falling back to APP_FALLBACK_LOCALE,
// then to any locale, then "".
func (t *MailTemplate) SubjectFor(ctx context.Context, locale string) string {
	return t.translate(ctx, t.Subject, locale)
}

// HTMLBodyFor is the HTML body in locale, with the same fallback.
func (t *MailTemplate) HTMLBodyFor(ctx context.Context, locale string) string {
	return t.translate(ctx, t.HTMLBody, locale)
}

// TextBodyFor is the text body in locale, with the same fallback.
func (t *MailTemplate) TextBodyFor(ctx context.Context, locale string) string {
	if t.TextBody == nil {
		return ""
	}
	return t.translate(ctx, *t.TextBody, locale)
}

// ExampleData returns the variables' examples, by name.
func (t *MailTemplate) ExampleData() map[string]any {
	data := map[string]any{}
	if t.Variables != nil {
		for _, v := range t.Variables.V {
			data[v.Name] = v.Example
		}
	}
	return data
}

// Versions returns its versions, oldest first.
func (t *MailTemplate) Versions(ctx context.Context) ([]MailTemplateVersion, error) {
	return model.Query[MailTemplateVersion]().WhereEq("mail_template_id", t.ID).OrderBy("version_number").Get(ctx)
}

// Logs returns the logs of emails rendered from it.
func (t *MailTemplate) Logs(ctx context.Context) ([]MailLog, error) {
	return model.Query[MailLog]().WhereEq("mail_template_id", t.ID).Get(ctx)
}

// PreviewURL is the signed (unless PreviewSignedURLs is off) preview URL, "" when previews are off.
func (t *MailTemplate) PreviewURL(ctx context.Context) (string, error) {
	return previewURL(ctx, "laravel-mail.preview.template", t.ID)
}

// CreateVersion snapshots the content as the next version (PHP MailTemplateObserver).
func (t *MailTemplate) CreateVersion(ctx context.Context, changeNote string) (MailTemplateVersion, error) {
	latest, err := model.Query[MailTemplateVersion]().WhereEq("mail_template_id", t.ID).Max[*int64](ctx, "version_number")
	if err != nil {
		return MailTemplateVersion{}, err
	}
	v := MailTemplateVersion{MailTemplateID: t.ID, Subject: t.Subject, HTMLBody: t.HTMLBody, TextBody: t.TextBody, VersionNumber: 1}
	if latest != nil {
		v.VersionNumber = *latest + 1
	}
	if changeNote != "" {
		v.ChangeNote = &changeNote
	}
	return v, model.Create(ctx, &v)
}

func templateCreated(ctx context.Context, e model.Created[MailTemplate]) error {
	_, err := e.Model.CreateVersion(ctx, "Initial version")
	return err
}

func templateUpdated(ctx context.Context, e model.Updated[MailTemplate]) error {
	for _, column := range []string{"subject", "html_body", "text_body"} {
		if _, ok := e.Changed(column); ok {
			_, err := e.Model.CreateVersion(ctx, "")
			return err
		}
	}
	return nil
}

// MailTemplateVersion is a content snapshot of a template (mail_template_versions).
type MailTemplateVersion struct {
	ID             uuid.UUID     `json:"id"`
	MailTemplateID uuid.UUID     `json:"mail_template_id"`
	Subject        Translations  `json:"subject"`
	HTMLBody       Translations  `json:"html_body" db:"html_body"`
	TextBody       *Translations `json:"text_body"`
	ChangeNote     *string       `json:"change_note"`
	Author         *string       `json:"author"`
	VersionNumber  int64         `json:"version_number"`
	CreatedAt      time.Time     `json:"created_at"`
}

func (MailTemplateVersion) TableName() string { return "mail_template_versions" }

// MailTrackingEvent is a delivery/bounce/open/click... event (mail_tracking_events).
type MailTrackingEvent struct {
	ID              uuid.UUID        `json:"id"`
	MailLogID       uuid.UUID        `json:"mail_log_id"`
	Type            EventType        `json:"type"`
	Provider        TrackingProvider `json:"provider"`
	ProviderEventID *string          `json:"provider_event_id"`
	Payload         *db.JSON[any]    `json:"payload"`
	Recipient       *string          `json:"recipient"`
	URL             *string          `json:"url" db:"url"`
	BounceType      *string          `json:"bounce_type"`
	OccurredAt      *time.Time       `json:"occurred_at"`
	CreatedAt       time.Time        `json:"created_at"`
}

func (MailTrackingEvent) TableName() string { return "mail_tracking_events" }

// IsHardBounce reports whether the bounce type reads as permanent (Permanent*, permanent* or hard).
func (e *MailTrackingEvent) IsHardBounce() bool { return isHardBounce(deref(e.BounceType)) }

func isHardBounce(bounceType string) bool {
	return strings.HasPrefix(bounceType, "Permanent") || strings.HasPrefix(bounceType, "permanent") || bounceType == "hard"
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func ptr[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// MailSuppression is an address that is not sent to (mail_suppressions).
type MailSuppression struct {
	ID           uuid.UUID         `json:"id"`
	Email        string            `json:"email"`
	Reason       SuppressionReason `json:"reason"`
	Provider     *string           `json:"provider"`
	MailLogID    *uuid.UUID        `json:"mail_log_id"`
	SuppressedAt time.Time         `json:"suppressed_at"`
	TenantID     *string           `json:"tenant_id"`
}

func (MailSuppression) TableName() string { return "mail_suppressions" }

func suppressionQuery(email, tenantID string) *model.Builder[MailSuppression] {
	q := model.Query[MailSuppression]().WhereEq("email", email)
	if tenantID != "" {
		return q.WhereEq("tenant_id", tenantID)
	}
	return q.WhereNull("tenant_id")
}

// Suppress adds an address by hand (ReasonManual); an existing row is kept. tenantID "" = none.
func Suppress(ctx context.Context, email, tenantID string) (MailSuppression, error) {
	if row, err := first(ctx, suppressionQuery(email, tenantID)); row != nil || err != nil {
		return deref(row), err
	}
	row := MailSuppression{Email: email, Reason: ReasonManual, SuppressedAt: time.Now(), TenantID: ptr(tenantID)}
	return row, model.Create(ctx, &row)
}

// Migrations creates the five tables (PHP's add_tags migration is merged in); Register adds them.
var Migrations = []db.Migration{{Name: "2026_12_09_100000_create_mail_tables", Run: createTables}}

func createTables(ctx context.Context) error {
	if err := schema.Create(ctx, "mail_templates", func(t *schema.Blueprint) {
		t.UUID("id").Primary()
		t.String("key").Unique()
		t.String("name")
		t.String("mailable_class").Nullable()
		t.JSON("subject")
		t.JSON("html_body")
		t.JSON("text_body").Nullable()
		t.JSON("variables").Nullable()
		t.LongText("layout").Nullable()
		t.String("tenant_id").Nullable().Index()
		t.Boolean("is_active").Default(true)
		t.Timestamps()
	}); err != nil {
		return err
	}
	if err := schema.Create(ctx, "mail_logs", func(t *schema.Blueprint) {
		t.UUID("id").Primary()
		t.String("mailer").Nullable()
		t.String("subject").Nullable()
		for _, c := range []string{"from", "to", "cc", "bcc", "reply_to"} {
			t.JSON(c).Nullable()
		}
		t.LongText("html_body").Nullable()
		t.LongText("text_body").Nullable()
		t.JSON("headers").Nullable()
		t.JSON("attachments").Nullable()
		t.JSON("metadata").Nullable()
		t.JSON("tags").Nullable()
		t.String("status").Default("pending").Index()
		t.String("provider_message_id").Nullable().Index()
		t.NullableUUIDMorphs("mailable")
		t.ForeignUUID("mail_template_id").Nullable().Index()
		t.String("tenant_id").Nullable().Index()
		t.Timestamps()
		t.Index("created_at")
	}); err != nil {
		return err
	}
	if err := schema.Create(ctx, "mail_template_versions", func(t *schema.Blueprint) {
		t.UUID("id").Primary()
		t.ForeignUUID("mail_template_id").References("mail_templates").CascadeOnDelete()
		t.JSON("subject")
		t.JSON("html_body")
		t.JSON("text_body").Nullable()
		t.String("change_note").Nullable()
		t.String("author").Nullable()
		t.Integer("version_number")
		t.Timestamp("created_at")
	}); err != nil {
		return err
	}
	if err := schema.Create(ctx, "mail_tracking_events", func(t *schema.Blueprint) {
		t.UUID("id").Primary()
		t.ForeignUUID("mail_log_id").References("mail_logs").CascadeOnDelete()
		t.String("type")
		t.String("provider")
		t.String("provider_event_id").Nullable().Index()
		t.JSON("payload").Nullable()
		t.String("recipient").Nullable()
		t.String("url").Nullable()
		t.String("bounce_type").Nullable()
		t.Timestamp("occurred_at").Nullable()
		t.Timestamp("created_at")
		t.Index("mail_log_id", "type")
	}); err != nil {
		return err
	}
	return schema.Create(ctx, "mail_suppressions", func(t *schema.Blueprint) {
		t.UUID("id").Primary()
		t.String("email").Index()
		t.String("reason")
		t.String("provider").Nullable()
		t.ForeignUUID("mail_log_id").Nullable().Index()
		t.Timestamp("suppressed_at")
		t.String("tenant_id").Nullable().Index()
		t.Unique("email", "tenant_id")
	})
}
