package laravelmail

import (
	"cmp"
	"context"
	"encoding/json"
	"html"
	"maps"
	"net/url"
	"regexp"
	"strings"

	"github.com/vanng822/go-premailer/premailer"
	"go.laravel.com/mail"
)

var placeholder = regexp.MustCompile(`\{!!\s*\$?([A-Za-z_][A-Za-z0-9_.]*)\s*!!\}|\{\{\s*\$?([A-Za-z_][A-Za-z0-9_.]*)\s*\}\}`)

// RenderString replaces {{ $name }} (HTML-escaped) and {!! $name !!} (raw) with values from data;
// the $ is optional and a.b reads nested maps. A missing variable renders "".
//
// ponytail: only Blade's echo tags; @if/@foreach directives stay as text. html/template is the
// upgrade if templates need logic.
func RenderString(template string, data map[string]any) string {
	return placeholder.ReplaceAllStringFunc(template, func(match string) string {
		groups := placeholder.FindStringSubmatch(match)
		raw, name := groups[1] != "", groups[1]+groups[2]
		var value any = data
		for key := range strings.SplitSeq(name, ".") {
			m, ok := value.(map[string]any)
			if !ok {
				value = nil
				break
			}
			value = m[key]
		}
		var text string
		switch v := value.(type) {
		case nil:
		case string:
			text = v
		default:
			b, _ := json.Marshal(v)
			text = string(b)
		}
		if raw {
			return text
		}
		return Escape(text)
	})
}

// Escape is PHP htmlspecialchars(ENT_QUOTES).
func Escape(text string) string {
	return strings.ReplaceAll(html.EscapeString(text), "&#39;", "&#039;")
}

// InlineCSS moves <style> rules into style attributes (PHP CssToInlineStyles).
func InlineCSS(doc string) (string, error) {
	options := premailer.NewOptions()
	options.CssToAttributes = false
	p, err := premailer.NewPremailerFromString(doc, options)
	if err != nil {
		return "", err
	}
	return p.Transform()
}

// Preview is the rendered subject, HTML and text ("" when the template has none) of a template.
type Preview struct {
	Subject string
	HTML    string
	Text    string
}

// renderer is what rendering needs from the app, taken when a mail is created because
// mail.Mailable's Build has no ctx.
type renderer struct {
	cfg      Config
	fallback string
}

func rendererFor(ctx context.Context) renderer {
	return renderer{cfg: settings(ctx), fallback: From(ctx).Locales().Fallback}
}

func (r renderer) locale(locale string) string {
	if locale == "" {
		return r.cfg.Locale
	}
	return locale
}

func (r renderer) content(t *MailTemplate, locale string) (subject, body, text string) {
	locale = r.locale(locale)
	if t.TextBody != nil {
		text = t.TextBody.TranslateWith(locale, r.fallback)
	}
	return t.Subject.TranslateWith(locale, r.fallback), t.HTMLBody.TranslateWith(locale, r.fallback), text
}

// html renders the body, wraps it in the template's layout (or TemplatesDefaultLayout) as slot,
// and inlines the CSS when TemplatesInlineCSS is on.
func (r renderer) html(t *MailTemplate, body string, data map[string]any) (string, error) {
	out := RenderString(body, data)
	if layout := cmp.Or(deref(t.Layout), r.cfg.TemplatesDefaultLayout); layout != "" {
		withSlot := maps.Clone(data)
		withSlot["slot"] = out
		out = RenderString(layout, withSlot)
	}
	if r.cfg.TemplatesInlineCSS {
		return InlineCSS(out)
	}
	return out, nil
}

func (r renderer) preview(t *MailTemplate, data map[string]any, locale string) (Preview, error) {
	merged := t.ExampleData()
	maps.Copy(merged, data)
	subject, body, text := r.content(t, locale)
	out, err := r.html(t, body, merged)
	if err != nil {
		return Preview{}, err
	}
	p := Preview{Subject: RenderString(subject, merged), HTML: out}
	if text != "" {
		p.Text = RenderString(text, merged)
	}
	return p, nil
}

// Preview renders the template with data over the variables' examples (PHP
// PreviewTemplateAction). locale "" = APP_LOCALE.
func (t *MailTemplate) Preview(ctx context.Context, data map[string]any, locale string) (Preview, error) {
	return rendererFor(ctx).preview(t, data, locale)
}

// TemplateMail is a mailable built from a stored template (PHP TemplateMailable /
// TemplateNotificationMailable). Create it with LoadTemplateMail (the active template with the
// key) or NewTemplateMail + UseTemplate; send it with [To] (logged and tracked) or mail.To
// (plain). Without a template the subject is "" and the body empty, like the PHP fallback.
type TemplateMail struct {
	Key       string
	Data      map[string]any
	Locale    string        // "" = APP_LOCALE
	Recipient string        // also the {email} of the unsubscribe URL
	Template  *MailTemplate // the resolved template
	renderer  renderer
}

// NewTemplateMail is a mail for the template key, without loading it.
func NewTemplateMail(ctx context.Context, key string, data map[string]any) TemplateMail {
	if data == nil {
		data = map[string]any{}
	}
	return TemplateMail{Key: key, Data: data, renderer: rendererFor(ctx)}
}

// LoadTemplateMail is a mail for the active template key (none when TemplatesEnabled is off or
// no template matches).
func LoadTemplateMail(ctx context.Context, key string, data map[string]any) (TemplateMail, error) {
	m := NewTemplateMail(ctx, key, data)
	if !m.renderer.cfg.TemplatesEnabled {
		return m, nil
	}
	t, err := FindActiveTemplate(ctx, key)
	m.Template = t
	return m, err
}

// UseTemplate uses this template instead of looking it up.
func (m TemplateMail) UseTemplate(t MailTemplate) TemplateMail {
	m.Template = &t
	return m
}

// WithLocale renders in this locale instead of APP_LOCALE.
func (m TemplateMail) WithLocale(locale string) TemplateMail {
	m.Locale = locale
	return m
}

// To sends to this address.
func (m TemplateMail) To(email string) TemplateMail {
	m.Recipient = email
	return m
}

// Build renders the template. A CSS inlining failure sends the HTML as written.
func (m TemplateMail) Build(ctx context.Context) mail.Message {
	msg := mail.Message{Headers: map[string]string{}}
	if m.Recipient != "" {
		msg.To = []mail.Address{mail.Addr(m.Recipient)}
	}
	if m.Template == nil {
		return msg
	}
	subject, body, text := m.renderer.content(m.Template, m.Locale)
	out, err := m.renderer.html(m.Template, body, m.Data)
	if err != nil {
		out = RenderString(body, m.Data)
	}
	msg.Subject, msg.HTML = RenderString(subject, m.Data), out
	msg.Headers["X-LaravelMail-TemplateID"] = m.Template.ID.String()
	if text != "" {
		msg.Text = RenderString(text, m.Data)
	}
	maps.Copy(msg.Headers, unsubscribeHeaders(m.renderer.cfg, m.Recipient))
	return msg
}

// UnsubscribeHeaders are List-Unsubscribe (+ List-Unsubscribe-Post for a URL) when
// UnsubscribeEnabled.
func UnsubscribeHeaders(ctx context.Context, recipient string) map[string]string {
	return unsubscribeHeaders(settings(ctx), recipient)
}

func unsubscribeHeaders(cfg Config, recipient string) map[string]string {
	headers := map[string]string{}
	if !cfg.UnsubscribeEnabled {
		return headers
	}
	var values []string
	if cfg.UnsubscribeURL != "" {
		values = append(values, "<"+strings.ReplaceAll(cfg.UnsubscribeURL, "{email}", url.QueryEscape(recipient))+">")
	}
	if cfg.UnsubscribeMailto != "" {
		values = append(values, "<mailto:"+cfg.UnsubscribeMailto+"?subject=unsubscribe>")
	}
	if len(values) == 0 {
		return headers
	}
	headers["List-Unsubscribe"] = strings.Join(values, ", ")
	if cfg.UnsubscribeURL != "" {
		headers["List-Unsubscribe-Post"] = "List-Unsubscribe=One-Click"
	}
	return headers
}
