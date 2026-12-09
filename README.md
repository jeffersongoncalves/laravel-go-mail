![Laravel Go Mail](banners/laravel-go-mail.png)

# Laravel Go Mail

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-mail?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-mail/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-mail/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-mail/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-mail?style=flat-square)](LICENSE.md)

Email logging, database templates and delivery tracking for [Laravel for Go](https://go.laravel.com). Every email sent through the package is logged (`mail_logs`), checked against a suppression list and, when enabled, gets an open pixel and tracked links. Translatable templates with automatic versions render into a mailable, with a layout, CSS inlining and `List-Unsubscribe` headers. SES (SNS), SendGrid, Postmark, Mailgun and Resend webhooks record delivery, bounce, complaint, open, click and deferral events, move the log's status, dispatch events and suppress hard bounces and complaints. On top: statistics, per-campaign reports by mail tag, signed previews, resend/retry and seven commands.

Go port of [jeffersongoncalves/laravel-mail](https://github.com/jeffersongoncalves/laravel-mail).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-mail
```

```go
import laravelmail "github.com/jeffersongoncalves/laravel-go-mail"

laravel.Options{
	Packages: []laravel.Package{laravelmail.New()}, // 5 tables, routes, commands, listeners
	// laravelmail.New(func(cfg *laravelmail.Config) { cfg.TemplatesDefaultLayout = layout })
}
```

Run the migrations: they create `mail_logs`, `mail_templates`, `mail_template_versions`, `mail_tracking_events` and `mail_suppressions`. Every option of the PHP config file is a field of `Config`, read from the env (below) and adjustable in `New`.

| Env | Default | |
|---|---|---|
| `LARAVEL_MAIL_LOGGING_ENABLED` | `true` | Log sent emails |
| `LARAVEL_MAIL_STORE_HTML` / `_STORE_TEXT` / `_STORE_ATTACHMENTS` | `true` | Store bodies / attachment metadata |
| `LARAVEL_MAIL_STORE_ATTACHMENT_FILES` | `false` | Also copy attachments to `{path}/{Y/m/d}/{uuid}_{name}` |
| `LARAVEL_MAIL_ATTACHMENTS_DISK` / `_ATTACHMENTS_PATH` | `local` / `mail-attachments` | |
| `LARAVEL_MAIL_PRUNE_ENABLED` / `_PRUNE_DAYS` | `true` / `30` | `mail:prune` |
| `LARAVEL_MAIL_PRUNE_POLICIES` | | Days per status, `delivered:30,bounced:90` |
| `LARAVEL_MAIL_SUPPRESSION_ENABLED` | `false` | Block suppressed addresses, auto-suppress |
| `LARAVEL_MAIL_AUTO_SUPPRESS_HARD_BOUNCES` / `_COMPLAINTS` | `true` | |
| `LARAVEL_MAIL_TRACKING_ENABLED` | `false` | Webhook route |
| `LARAVEL_MAIL_TRACKING_ROUTE_PREFIX` | `webhooks/mail` | |
| `LARAVEL_MAIL_{SES,SENDGRID,POSTMARK,MAILGUN,RESEND}_ENABLED` | `false` | Per provider |
| `LARAVEL_MAIL_SES_VERIFY_SIGNATURE` | `false` | Verify SNS signatures |
| `LARAVEL_MAIL_SENDGRID_VERIFICATION_KEY` / `_SIGNING_SECRET` | | ECDSA public key |
| `LARAVEL_MAIL_POSTMARK_WEBHOOK_USERNAME` / `_PASSWORD` | | Basic auth |
| `LARAVEL_MAIL_MAILGUN_SIGNING_KEY` | | HMAC key |
| `LARAVEL_MAIL_RESEND_SIGNING_SECRET` | | Svix secret (`whsec_...`) |
| `LARAVEL_MAIL_PIXEL_OPEN_TRACKING` / `_CLICK_TRACKING` | `false` | Pixel and link rewriting |
| `LARAVEL_MAIL_PIXEL_ROUTE_PREFIX` | `mail/t` | |
| `LARAVEL_MAIL_PIXEL_SIGNING_KEY` | `APP_KEY` | HMAC key of tracking URLs |
| `LARAVEL_MAIL_CAMPAIGNS_ENABLED` | `false` | Record tags on the log |
| `LARAVEL_MAIL_TEMPLATES_ENABLED` | `true` | |
| `LARAVEL_MAIL_DEFAULT_LAYOUT` | | Layout with `{!! $slot !!}` |
| `LARAVEL_MAIL_INLINE_CSS` | `true` | Inline `<style>` rules |
| `LARAVEL_MAIL_UNSUBSCRIBE_ENABLED` / `_URL` / `_MAILTO` | `false` | `List-Unsubscribe`; `{email}` in the URL |
| `LARAVEL_MAIL_RETRY_ENABLED` / `_RETRY_MAX_ATTEMPTS` | `false` / `3` | |
| `LARAVEL_MAIL_PREVIEW_ENABLED` / `_PREVIEW_SIGNED_URLS` | `false` / `true` | |
| `LARAVEL_MAIL_PREVIEW_ROUTE_PREFIX` | `mail/preview` | |
| `LARAVEL_MAIL_TENANT_ENABLED` | `false` | Scope logs and suppressions by `tenant_id` |
| `APP_LOCALE`, `APP_FALLBACK_LOCALE`, `APP_AVAILABLE_LOCALES` | `en` | Template locales |

## Usage

```go
// Send through the pipeline: suppression check, X-LaravelMail-ID, pixel/links, send, log.
delivery, err := laravelmail.To(mail.Addr("taylor@example.com")).
	Tenant("acme").
	Metadata("order", 42).
	ForModel("App\\Models\\Order", order.ID).
	Send(ctx, mail.Message{Subject: "Shipped", HTML: html, Tags: map[string]string{"campaign": "black-friday"}})
delivery.Suppressed // true when a recipient is suppressed; nothing was sent
delivery.Log        // *MailLog, nil when logging is off

// Templates: translatable subject/html/text, variables with examples, versions on every change.
m, err := laravelmail.LoadTemplateMail(ctx, "welcome", map[string]any{"name": "Taylor"})
laravelmail.To(mail.Addr("taylor@example.com")).Send(ctx, m.WithLocale("pt_BR").To("taylor@example.com"))
laravelmail.SendTemplate(ctx, "welcome", "taylor@example.com", data, "pt_BR") // the channel
preview, err := template.Preview(ctx, data, "en") // Subject, HTML, Text
versions, err := template.Versions(ctx)

// Tracking, stats and campaigns.
laravelmail.Record(ctx, &log, laravelmail.EventOpened, laravelmail.ProviderPixel, laravelmail.EventDetails{})
laravelmail.LastDays(7).DeliveryRate(ctx)
stats, err := laravelmail.CampaignReport{}.Stats(ctx, "black-friday") // stats.ToMap()

// Resend and retry.
laravelmail.Resend(ctx, &log)
laravelmail.Retry(ctx, &log) // false when disabled or out of attempts
log.PreviewURL(ctx)          // signed URL, "" when previews are off
```

Templates use `{{ $name }}` (escaped), `{!! $name !!}` (raw) and `{{ user.name }}` for nested data. A campaign is the value of a mail tag (`mail.Message.Tags`).

Events (`go.laravel.com/event`): `MailDelivered`, `MailBounced`, `MailComplained`, `MailOpened`, `MailClicked`, `MailDeferred`, each with `MailLog` and `TrackingEvent`. Recording the same provider event twice does nothing the second time.

### Routes and commands

| | |
|---|---|
| `POST /webhooks/mail/{ses,sendgrid,postmark,mailgun,resend}` | `503` tracking off, `404` provider off, `403` bad signature, `200 {"message":"OK"}` |
| `GET /mail/t/pixel/{id}?sig=` | 1x1 GIF; a valid signature records an open |
| `GET /mail/t/click/{id}?url=&sig=` | Records a click and redirects; `404` off, `403` bad signature, `400` unsafe URL |
| `GET /mail/preview/mail-log/{id}`, `/mail/preview/template/{id}?locale=` | Signed previews (`web` group) |
| `mail:prune [--days=]` | Delete old logs (and stored attachments), per-status policies |
| `mail:unsuppress <email>` | |
| `mail:retry [--status=failed\|bounced] [--hours=24] [--limit=100]` | Skips hard bounces |
| `mail:send-test [--locale=] [--data=<json>] <key> <email>` | |
| `mail:templates` | Key, name, active, locales, versions, last update |
| `mail:stats [--days=7]` | |
| `mail:campaign [--days=30] [--links=10] [tag]` | |

## Errors and differences

Functions return `error`. Webhook routes answer like the PHP controller. Differences from the PHP package:

- Laravel for Go has no `MessageSending`/`MessageSent` events, so logging, suppression and tracking happen when you send through `laravelmail.To(..).Send(..)`/`laravelmail.Send(..)`; emails sent with `go.laravel.com/mail` directly aren't logged.
- A failed transport send is logged with status `failed` before the error returns, so `mail:retry` has something to retry (PHP never sets `failed`).
- Metadata, tenant and the related model are set on the send (`Metadata`, `Tenant`, `ForModel`) instead of coming from the mailable's view data.
- Templates replace only Blade echo tags (`{{ }}` / `{!! !!}`), not directives (`@if`, `@foreach`). spatie/laravel-translatable is replaced by a JSON `Translations` column with the same storage format. `Mailable.Build` has no context, so `TemplateMail` captures the config and fallback locale when it's created. CSS is inlined with [go-premailer](https://github.com/vanng822/go-premailer).
- `TemplateMailChannel` is `SendTemplate()`; there is no notification channel. The locale is passed instead of `app()->setLocale()`.
- Postmark and SES signatures are checked in this module (PHP semantics: Postmark accepts a username or a password alone, SNS has no topic pin or age limit); SendGrid, Mailgun and Resend use [laravel-go-webhook-signatures](https://github.com/jeffersongoncalves/laravel-go-webhook-signatures).
- Table names, models and the tenant column are fixed; route middleware isn't configurable (webhooks and tracking use the bare group, previews `web`). The `add_tags` migration is merged into the create migration. Provider `enabled` flags and every other option get env vars.
- Stats and campaign reports aggregate rows in Go instead of SQL `GROUP BY`; daily stats are by UTC date.
- `provider_message_id` stays empty for sends: Laravel for Go transports don't return the provider's id. Set it yourself to match webhooks.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
