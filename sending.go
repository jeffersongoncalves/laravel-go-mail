package laravelmail

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"
	"uuid"

	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/mail"
	"go.laravel.com/model"
	"go.laravel.com/storage"
)

// Delivery is what happened to a send.
type Delivery struct {
	// Suppressed is true when nothing was sent because a To address is on the suppression list.
	Suppressed bool
	// Log is the log of the sent email, nil when LoggingEnabled is off or the email was suppressed.
	Log *MailLog
}

// Sent reports whether the email went out.
func (d Delivery) Sent() bool { return !d.Suppressed }

// PendingMail is an email waiting for its mailable, like mail.Mailer, with the extras the log
// records: the tenant, metadata and the model it belongs to. Methods return a modified copy.
type PendingMail struct {
	to, cc, bcc  []mail.Recipient
	mailer       string
	tenant       string
	metadata     map[string]any
	mailableType string
	mailableID   *uuid.UUID
}

// To starts a logged, tracked email to these recipients.
func To(recipients ...mail.Recipient) PendingMail { return PendingMail{}.To(recipients...) }

// Send sends a mailable that sets its own recipients through the pipeline.
func Send(ctx context.Context, mailable mail.Mailable) (Delivery, error) {
	return PendingMail{}.Send(ctx, mailable)
}

func (p PendingMail) To(recipients ...mail.Recipient) PendingMail {
	p.to = append(slices.Clone(p.to), recipients...)
	return p
}

func (p PendingMail) CC(recipients ...mail.Recipient) PendingMail {
	p.cc = append(slices.Clone(p.cc), recipients...)
	return p
}

func (p PendingMail) BCC(recipients ...mail.Recipient) PendingMail {
	p.bcc = append(slices.Clone(p.bcc), recipients...)
	return p
}

// Mailer sends through this mailer instead of MAIL_MAILER.
func (p PendingMail) Mailer(name string) PendingMail {
	p.mailer = name
	return p
}

// Tenant is PHP's __tenant_id: it scopes the suppression check and is stored on the log when
// TenantEnabled.
func (p PendingMail) Tenant(tenantID string) PendingMail {
	p.tenant = tenantID
	return p
}

// Metadata adds a value to the log's metadata.
func (p PendingMail) Metadata(key string, value any) PendingMail {
	p.metadata = maps.Clone(p.metadata)
	if p.metadata == nil {
		p.metadata = map[string]any{}
	}
	p.metadata[key] = value
	return p
}

// ForModel is the model the email is about (PHP HasMailLogs): mailable_type / mailable_id.
func (p PendingMail) ForModel(mailableType string, id uuid.UUID) PendingMail {
	p.mailableType, p.mailableID = mailableType, &id
	return p
}

func (p PendingMail) mail() *mail.Mailer {
	m := mail.To(p.to...)
	if p.mailer != "" {
		m = m.Use(p.mailer)
	}
	return m.CC(p.cc...).BCC(p.bcc...)
}

// Send checks suppression, tags, tracks, sends and logs. A transport failure is logged with
// status failed before the error returns.
func (p PendingMail) Send(ctx context.Context, mailable mail.Mailable) (Delivery, error) {
	cfg, mailer := settings(ctx), p.mail()
	email, err := mailer.Render(ctx, mailable)
	if err != nil {
		return Delivery{}, err
	}
	tenant := ""
	if cfg.TenantEnabled {
		tenant = p.tenant
	}
	if cfg.SuppressionEnabled {
		var emails []string
		for _, a := range email.To {
			emails = append(emails, a.Email)
		}
		if suppressed, err := IsSuppressed(ctx, emails, tenant); suppressed || err != nil {
			return Delivery{Suppressed: suppressed}, err
		}
	}
	if !cfg.LoggingEnabled {
		return Delivery{}, mailer.SendEmail(ctx, email)
	}

	id := uuid.NewV7()
	email.ID = id.String()
	if email.Headers == nil {
		email.Headers = map[string]string{}
	}
	email.Headers["X-LaravelMail-ID"] = id.String()
	if email.HTML != "" && cfg.PixelOpenTracking {
		email.HTML = InjectPixel(ctx, email.HTML, id.String())
	}
	if email.HTML != "" && cfg.PixelClickTracking {
		email.HTML = RewriteLinks(ctx, email.HTML, id.String())
	}
	if sendErr := mailer.SendEmail(ctx, email); sendErr != nil {
		if _, err := p.log(ctx, id, email, StatusFailed, tenant); err != nil {
			return Delivery{}, err
		}
		return Delivery{}, sendErr
	}
	log, err := p.log(ctx, id, email, StatusSent, tenant)
	return Delivery{Log: log}, err
}

func addresses(list ...mail.Address) Addresses {
	if len(list) == 0 || list[0].Email == "" {
		return nil
	}
	out := make([]MailAddress, len(list))
	for i, a := range list {
		out[i] = MailAddress{Email: a.Email, Name: a.Name}
	}
	return &db.JSON[[]MailAddress]{V: out}
}

func (p PendingMail) log(ctx context.Context, id uuid.UUID, email *mail.Email, status MailStatus, tenant string) (*MailLog, error) {
	cfg := settings(ctx)
	log := MailLog{
		ID:           id,
		Mailer:       ptr(cmp.Or(p.mailer, config.From(ctx).Mail.Mailer)),
		Subject:      &email.Subject,
		From:         addresses(email.From),
		To:           addresses(email.To...),
		CC:           addresses(email.CC...),
		BCC:          addresses(email.BCC...),
		ReplyTo:      addresses(email.ReplyTo...),
		Headers:      &db.JSON[map[string]string]{V: email.Headers},
		Status:       status,
		MailableType: ptr(p.mailableType),
		MailableID:   p.mailableID,
		TenantID:     ptr(tenant),
	}
	if cfg.StoreHTMLBody {
		log.HTMLBody = ptr(email.HTML)
	}
	if cfg.StoreTextBody {
		log.TextBody = ptr(email.Text)
	}
	if len(p.metadata) > 0 {
		log.Metadata = &db.JSON[map[string]any]{V: p.metadata}
	}
	if cfg.CampaignsEnabled && len(email.Tags) > 0 {
		var tags []string
		for _, name := range slices.Sorted(maps.Keys(email.Tags)) {
			if !slices.Contains(tags, email.Tags[name]) {
				tags = append(tags, email.Tags[name])
			}
		}
		log.Tags = &db.JSON[[]string]{V: tags}
	}
	if templateID, err := uuid.Parse(email.Headers["X-LaravelMail-TemplateID"]); err == nil {
		log.MailTemplateID = &templateID
	}
	if cfg.StoreAttachments && len(email.Attachments) > 0 {
		attachments, err := logAttachments(ctx, cfg, email.Attachments)
		if err != nil {
			return nil, err
		}
		log.Attachments = &db.JSON[[]LoggedAttachment]{V: attachments}
	}
	return &log, model.Create(ctx, &log)
}

// logAttachments returns [{filename, content_type, size, path?, disk?}]; files go to
// {AttachmentsPath}/{Y/m/d}/{uuid}_{filename} when StoreAttachmentFiles.
func logAttachments(ctx context.Context, cfg Config, attachments []mail.Attachment) ([]LoggedAttachment, error) {
	var logged []LoggedAttachment
	for _, a := range attachments {
		data, err := a.Read(ctx)
		if err != nil {
			return nil, err
		}
		entry := LoggedAttachment{Filename: a.Name(), ContentType: a.ContentType(), Size: len(data)}
		if cfg.StoreAttachmentFiles {
			entry.Path = strings.TrimRight(cfg.AttachmentsPath, "/") + "/" + time.Now().UTC().Format("2006/01/02") +
				"/" + uuid.New().String() + "_" + a.Name()
			entry.Disk = cfg.AttachmentsDisk
			if err := storage.Use(cfg.AttachmentsDisk).Put(ctx, entry.Path, data); err != nil {
				return nil, err
			}
		}
		logged = append(logged, entry)
	}
	return logged, nil
}

// IsSuppressed reports whether any address is suppressed (for tenantID when not "").
func IsSuppressed(ctx context.Context, emails []string, tenantID string) (bool, error) {
	if len(emails) == 0 {
		return false, nil
	}
	q := model.Query[MailSuppression]().WhereIn("email", emails)
	if tenantID != "" {
		q = q.WhereEq("tenant_id", tenantID)
	}
	return q.Exists(ctx)
}

func mailAddresses(list Addresses) []mail.Address {
	if list == nil {
		return nil
	}
	out := make([]mail.Address, len(list.V))
	for i, a := range list.V {
		out[i] = mail.Addr(a.Email, a.Name)
	}
	return out
}

// Resend sends a logged email again from its stored fields (PHP ResendMailAction); the new send
// is logged as a new row.
func Resend(ctx context.Context, log *MailLog) (Delivery, error) {
	msg := mail.Message{
		Subject: deref(log.Subject), To: mailAddresses(log.To), CC: mailAddresses(log.CC),
		BCC: mailAddresses(log.BCC), ReplyTo: mailAddresses(log.ReplyTo),
		HTML: deref(log.HTMLBody), Text: deref(log.TextBody),
	}
	if from := mailAddresses(log.From); len(from) > 0 {
		msg.From = from[0]
	}
	return PendingMail{mailer: deref(log.Mailer), tenant: deref(log.TenantID)}.Send(ctx, msg)
}

// Retry resends a failed log (PHP RetryFailedMailAction): false when RetryEnabled is off or
// metadata.retry_count reached RetryMaxAttempts; otherwise counts the attempt, sets
// last_retry_at and moves the log back to pending.
func Retry(ctx context.Context, log *MailLog) (bool, error) {
	cfg := settings(ctx)
	if !cfg.RetryEnabled {
		return false, nil
	}
	metadata := map[string]any{}
	if log.Metadata != nil {
		metadata = maps.Clone(log.Metadata.V)
	}
	count := 0
	switch n := metadata["retry_count"].(type) {
	case float64:
		count = int(n)
	case int:
		count = n
	}
	if count >= cfg.RetryMaxAttempts {
		return false, nil
	}
	if _, err := Resend(ctx, log); err != nil {
		return false, err
	}
	metadata["retry_count"] = count + 1
	metadata["last_retry_at"] = time.Now().UTC().Format(time.RFC3339)
	return true, model.Update(ctx, log, db.Values{"metadata": &db.JSON[map[string]any]{V: metadata}, "status": StatusPending})
}

// SendTemplate sends the active template key to email (PHP TemplateMailChannel /
// mail:send-test). locale "" = APP_LOCALE.
func SendTemplate(ctx context.Context, key, email string, data map[string]any, locale string) (Delivery, error) {
	m, err := LoadTemplateMail(ctx, key, data)
	if err != nil {
		return Delivery{}, err
	}
	return Send(ctx, m.WithLocale(locale).To(email))
}
