// Package laravelmail is email logging, database templates and delivery tracking for Laravel for
// Go.
//
// Send through [To] / [Send] and every email is logged (mail_logs), checked against the
// suppression list and, when enabled, gets an open pixel and tracked links. Translatable
// templates with versions render into [TemplateMail]. SES, SendGrid, Postmark, Mailgun and Resend
// webhooks (and the pixel) record tracking events, move the log's status, dispatch Mail* events
// and suppress hard bounces and complaints. On top: statistics, campaign reports by tag, signed
// previews, and the mail:prune, mail:unsuppress, mail:retry, mail:send-test, mail:templates,
// mail:stats and mail:campaign commands.
package laravelmail

import (
	"context"
	"strconv"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
)

// Config holds every option of the PHP config/laravel-mail.php, read from the env by Register
// and adjustable in code with New's configure functions.
type Config struct {
	// Locale is APP_LOCALE (default en): the locale templates render in.
	Locale string

	LoggingEnabled       bool   // LARAVEL_MAIL_LOGGING_ENABLED (true)
	StoreHTMLBody        bool   // LARAVEL_MAIL_STORE_HTML (true)
	StoreTextBody        bool   // LARAVEL_MAIL_STORE_TEXT (true)
	StoreAttachments     bool   // LARAVEL_MAIL_STORE_ATTACHMENTS (true): name, type and size
	StoreAttachmentFiles bool   // LARAVEL_MAIL_STORE_ATTACHMENT_FILES (false): copy the files to a disk
	AttachmentsDisk      string // LARAVEL_MAIL_ATTACHMENTS_DISK (local)
	AttachmentsPath      string // LARAVEL_MAIL_ATTACHMENTS_PATH (mail-attachments)

	PruneEnabled       bool // LARAVEL_MAIL_PRUNE_ENABLED (true)
	PruneOlderThanDays int  // LARAVEL_MAIL_PRUNE_DAYS (30)
	// PrunePolicies is LARAVEL_MAIL_PRUNE_POLICIES (delivered:30,bounced:90): days per status,
	// replacing PruneOlderThanDays when set.
	PrunePolicies map[string]int

	SuppressionEnabled      bool // LARAVEL_MAIL_SUPPRESSION_ENABLED (false)
	AutoSuppressHardBounces bool // LARAVEL_MAIL_AUTO_SUPPRESS_HARD_BOUNCES (true)
	AutoSuppressComplaints  bool // LARAVEL_MAIL_AUTO_SUPPRESS_COMPLAINTS (true)

	TrackingEnabled         bool   // LARAVEL_MAIL_TRACKING_ENABLED (false): the webhook route
	TrackingRoutePrefix     string // LARAVEL_MAIL_TRACKING_ROUTE_PREFIX (webhooks/mail)
	SESEnabled              bool   // LARAVEL_MAIL_SES_ENABLED (false)
	SESVerifySignature      bool   // LARAVEL_MAIL_SES_VERIFY_SIGNATURE (false)
	SendGridEnabled         bool   // LARAVEL_MAIL_SENDGRID_ENABLED (false)
	SendGridVerificationKey string // LARAVEL_MAIL_SENDGRID_VERIFICATION_KEY: the ECDSA public key
	SendGridSigningSecret   string // LARAVEL_MAIL_SENDGRID_SIGNING_SECRET: the key when no verification key is set
	PostmarkEnabled         bool   // LARAVEL_MAIL_POSTMARK_ENABLED (false)
	PostmarkUsername        string // LARAVEL_MAIL_POSTMARK_WEBHOOK_USERNAME
	PostmarkPassword        string // LARAVEL_MAIL_POSTMARK_WEBHOOK_PASSWORD
	MailgunEnabled          bool   // LARAVEL_MAIL_MAILGUN_ENABLED (false)
	MailgunSigningKey       string // LARAVEL_MAIL_MAILGUN_SIGNING_KEY
	ResendEnabled           bool   // LARAVEL_MAIL_RESEND_ENABLED (false)
	ResendSigningSecret     string // LARAVEL_MAIL_RESEND_SIGNING_SECRET

	PixelOpenTracking  bool   // LARAVEL_MAIL_PIXEL_OPEN_TRACKING (false)
	PixelClickTracking bool   // LARAVEL_MAIL_PIXEL_CLICK_TRACKING (false)
	PixelRoutePrefix   string // LARAVEL_MAIL_PIXEL_ROUTE_PREFIX (mail/t)
	PixelSigningKey    string // LARAVEL_MAIL_PIXEL_SIGNING_KEY, else APP_KEY

	CampaignsEnabled bool // LARAVEL_MAIL_CAMPAIGNS_ENABLED (false): record tags on the log

	TemplatesEnabled       bool   // LARAVEL_MAIL_TEMPLATES_ENABLED (true)
	TemplatesDefaultLayout string // LARAVEL_MAIL_DEFAULT_LAYOUT: a layout with {!! $slot !!}
	TemplatesInlineCSS     bool   // LARAVEL_MAIL_INLINE_CSS (true)
	UnsubscribeEnabled     bool   // LARAVEL_MAIL_UNSUBSCRIBE_ENABLED (false)
	UnsubscribeURL         string // LARAVEL_MAIL_UNSUBSCRIBE_URL, {email} for the URL-encoded recipient
	UnsubscribeMailto      string // LARAVEL_MAIL_UNSUBSCRIBE_MAILTO

	RetryEnabled     bool // LARAVEL_MAIL_RETRY_ENABLED (false)
	RetryMaxAttempts int  // LARAVEL_MAIL_RETRY_MAX_ATTEMPTS (3)

	PreviewEnabled     bool   // LARAVEL_MAIL_PREVIEW_ENABLED (false)
	PreviewRoutePrefix string // LARAVEL_MAIL_PREVIEW_ROUTE_PREFIX (mail/preview)
	PreviewSignedURLs  bool   // LARAVEL_MAIL_PREVIEW_SIGNED_URLS (true)

	TenantEnabled bool // LARAVEL_MAIL_TENANT_ENABLED (false): scope logs and suppressions by tenant_id
}

// DefaultConfig is the config without env vars (the PHP config file's defaults).
func DefaultConfig() Config {
	return Config{
		Locale:                  "en",
		LoggingEnabled:          true,
		StoreHTMLBody:           true,
		StoreTextBody:           true,
		StoreAttachments:        true,
		AttachmentsDisk:         "local",
		AttachmentsPath:         "mail-attachments",
		PruneEnabled:            true,
		PruneOlderThanDays:      30,
		PrunePolicies:           map[string]int{},
		AutoSuppressHardBounces: true,
		AutoSuppressComplaints:  true,
		TrackingRoutePrefix:     "webhooks/mail",
		PixelRoutePrefix:        "mail/t",
		TemplatesEnabled:        true,
		TemplatesInlineCSS:      true,
		RetryMaxAttempts:        3,
		PreviewRoutePrefix:      "mail/preview",
		PreviewSignedURLs:       true,
	}
}

// ConfigFromEnv is DefaultConfig overridden by the env.
func ConfigFromEnv(env *config.Env) Config {
	d := DefaultConfig()
	policies := map[string]int{}
	for pair := range strings.SplitSeq(env.String("LARAVEL_MAIL_PRUNE_POLICIES", ""), ",") {
		status, days, ok := strings.Cut(pair, ":")
		if n, err := strconv.Atoi(strings.TrimSpace(days)); ok && err == nil {
			policies[strings.TrimSpace(status)] = n
		}
	}
	return Config{
		Locale:                  env.String("APP_LOCALE", d.Locale),
		LoggingEnabled:          env.Bool("LARAVEL_MAIL_LOGGING_ENABLED", d.LoggingEnabled),
		StoreHTMLBody:           env.Bool("LARAVEL_MAIL_STORE_HTML", d.StoreHTMLBody),
		StoreTextBody:           env.Bool("LARAVEL_MAIL_STORE_TEXT", d.StoreTextBody),
		StoreAttachments:        env.Bool("LARAVEL_MAIL_STORE_ATTACHMENTS", d.StoreAttachments),
		StoreAttachmentFiles:    env.Bool("LARAVEL_MAIL_STORE_ATTACHMENT_FILES", d.StoreAttachmentFiles),
		AttachmentsDisk:         env.String("LARAVEL_MAIL_ATTACHMENTS_DISK", d.AttachmentsDisk),
		AttachmentsPath:         env.String("LARAVEL_MAIL_ATTACHMENTS_PATH", d.AttachmentsPath),
		PruneEnabled:            env.Bool("LARAVEL_MAIL_PRUNE_ENABLED", d.PruneEnabled),
		PruneOlderThanDays:      env.Int("LARAVEL_MAIL_PRUNE_DAYS", d.PruneOlderThanDays),
		PrunePolicies:           policies,
		SuppressionEnabled:      env.Bool("LARAVEL_MAIL_SUPPRESSION_ENABLED", d.SuppressionEnabled),
		AutoSuppressHardBounces: env.Bool("LARAVEL_MAIL_AUTO_SUPPRESS_HARD_BOUNCES", d.AutoSuppressHardBounces),
		AutoSuppressComplaints:  env.Bool("LARAVEL_MAIL_AUTO_SUPPRESS_COMPLAINTS", d.AutoSuppressComplaints),
		TrackingEnabled:         env.Bool("LARAVEL_MAIL_TRACKING_ENABLED", d.TrackingEnabled),
		TrackingRoutePrefix:     env.String("LARAVEL_MAIL_TRACKING_ROUTE_PREFIX", d.TrackingRoutePrefix),
		SESEnabled:              env.Bool("LARAVEL_MAIL_SES_ENABLED", d.SESEnabled),
		SESVerifySignature:      env.Bool("LARAVEL_MAIL_SES_VERIFY_SIGNATURE", d.SESVerifySignature),
		SendGridEnabled:         env.Bool("LARAVEL_MAIL_SENDGRID_ENABLED", d.SendGridEnabled),
		SendGridVerificationKey: env.String("LARAVEL_MAIL_SENDGRID_VERIFICATION_KEY", ""),
		SendGridSigningSecret:   env.String("LARAVEL_MAIL_SENDGRID_SIGNING_SECRET", ""),
		PostmarkEnabled:         env.Bool("LARAVEL_MAIL_POSTMARK_ENABLED", d.PostmarkEnabled),
		PostmarkUsername:        env.String("LARAVEL_MAIL_POSTMARK_WEBHOOK_USERNAME", ""),
		PostmarkPassword:        env.String("LARAVEL_MAIL_POSTMARK_WEBHOOK_PASSWORD", ""),
		MailgunEnabled:          env.Bool("LARAVEL_MAIL_MAILGUN_ENABLED", d.MailgunEnabled),
		MailgunSigningKey:       env.String("LARAVEL_MAIL_MAILGUN_SIGNING_KEY", ""),
		ResendEnabled:           env.Bool("LARAVEL_MAIL_RESEND_ENABLED", d.ResendEnabled),
		ResendSigningSecret:     env.String("LARAVEL_MAIL_RESEND_SIGNING_SECRET", ""),
		PixelOpenTracking:       env.Bool("LARAVEL_MAIL_PIXEL_OPEN_TRACKING", d.PixelOpenTracking),
		PixelClickTracking:      env.Bool("LARAVEL_MAIL_PIXEL_CLICK_TRACKING", d.PixelClickTracking),
		PixelRoutePrefix:        env.String("LARAVEL_MAIL_PIXEL_ROUTE_PREFIX", d.PixelRoutePrefix),
		PixelSigningKey:         env.String("LARAVEL_MAIL_PIXEL_SIGNING_KEY", ""),
		CampaignsEnabled:        env.Bool("LARAVEL_MAIL_CAMPAIGNS_ENABLED", d.CampaignsEnabled),
		TemplatesEnabled:        env.Bool("LARAVEL_MAIL_TEMPLATES_ENABLED", d.TemplatesEnabled),
		TemplatesDefaultLayout:  env.String("LARAVEL_MAIL_DEFAULT_LAYOUT", ""),
		TemplatesInlineCSS:      env.Bool("LARAVEL_MAIL_INLINE_CSS", d.TemplatesInlineCSS),
		UnsubscribeEnabled:      env.Bool("LARAVEL_MAIL_UNSUBSCRIBE_ENABLED", d.UnsubscribeEnabled),
		UnsubscribeURL:          env.String("LARAVEL_MAIL_UNSUBSCRIBE_URL", ""),
		UnsubscribeMailto:       env.String("LARAVEL_MAIL_UNSUBSCRIBE_MAILTO", ""),
		RetryEnabled:            env.Bool("LARAVEL_MAIL_RETRY_ENABLED", d.RetryEnabled),
		RetryMaxAttempts:        env.Int("LARAVEL_MAIL_RETRY_MAX_ATTEMPTS", d.RetryMaxAttempts),
		PreviewEnabled:          env.Bool("LARAVEL_MAIL_PREVIEW_ENABLED", d.PreviewEnabled),
		PreviewRoutePrefix:      env.String("LARAVEL_MAIL_PREVIEW_ROUTE_PREFIX", d.PreviewRoutePrefix),
		PreviewSignedURLs:       env.Bool("LARAVEL_MAIL_PREVIEW_SIGNED_URLS", d.PreviewSignedURLs),
		TenantEnabled:           env.Bool("LARAVEL_MAIL_TENANT_ENABLED", d.TenantEnabled),
	}
}

// Package registers the config, migrations, listeners, routes and commands.
type Package struct {
	configure []func(cfg *Config)
	config    Config
	locales   Locales
}

// New returns the package; configure runs after the env is read (the PHP config file's role).
func New(configure ...func(cfg *Config)) *Package { return &Package{configure: configure} }

// From returns the registered package.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

// Config returns the package config.
func (p *Package) Config() Config { return p.config }

// Locales returns the template locales.
func (p *Package) Locales() Locales { return p.locales }

func settings(ctx context.Context) Config { return From(ctx).config }

func path(prefix, rest string) string { return "/" + strings.Trim(prefix, "/") + "/" + rest }

// Register reads the env and adds everything.
func (p *Package) Register(app *laravel.Registrar) error {
	cfg := ConfigFromEnv(app.Env())
	for _, c := range p.configure {
		c(&cfg)
	}
	p.config, p.locales = cfg, LocalesFromEnv(app.Env())
	app.Services(p)
	app.Migrations(Migrations...)
	app.Commands(&PruneCommand{}, &UnsuppressCommand{}, &RetryCommand{}, &SendTestCommand{},
		&ListTemplatesCommand{}, &StatsCommand{}, &CampaignCommand{})
	app.Listeners(
		laravel.ListenAtDispatch(templateCreated),
		laravel.ListenAtDispatch(templateUpdated),
		laravel.Listen(suppressBounce),
		laravel.Listen(suppressComplaint),
	)
	app.Bare(func(route *routing.Router, _ *config.Config) {
		route.Post(path(cfg.TrackingRoutePrefix, "{provider}"), Webhook).Name("laravel-mail.webhook")
		route.Get(path(cfg.PixelRoutePrefix, "pixel/{id}"), Pixel).Name("laravel-mail.tracking.pixel")
		route.Get(path(cfg.PixelRoutePrefix, "click/{id}"), Click).Name("laravel-mail.tracking.click")
	})
	app.Web(func(route *routing.Router, _ *config.Config) {
		route.Get(path(cfg.PreviewRoutePrefix, "mail-log/{id}"), ShowMailLog).Name("laravel-mail.preview.mail-log")
		route.Get(path(cfg.PreviewRoutePrefix, "template/{id}"), ShowTemplate).Name("laravel-mail.preview.template")
	})
	return nil
}
