package laravelmail

import (
	"cmp"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	webhooksignatures "github.com/jeffersongoncalves/laravel-go-webhook-signatures"
	"go.laravel.com/httpclient"
	"go.laravel.com/web"
)

const maxBody = 10 << 20

func reply(status int, message string) *web.Response {
	return web.JSON(map[string]string{"message": message}).WithStatus(status)
}

func (cfg Config) providerEnabled(provider string) bool {
	return map[string]bool{"ses": cfg.SESEnabled, "sendgrid": cfg.SendGridEnabled, "postmark": cfg.PostmarkEnabled,
		"mailgun": cfg.MailgunEnabled, "resend": cfg.ResendEnabled}[provider]
}

// Webhook is POST /webhooks/mail/{provider}: 503 when TrackingEnabled is off, 404 for a provider
// that isn't enabled, 403 when the signature doesn't hold, otherwise 200 {"message":"OK"}.
func Webhook(r *web.Request) *web.Response {
	provider, cfg := r.PathValue("provider"), settings(r)
	if !cfg.TrackingEnabled {
		return reply(503, "Tracking disabled")
	}
	if !cfg.providerEnabled(provider) {
		return reply(404, "Provider not enabled")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		return web.Fail(err)
	}
	payload := parse(body)
	if !ValidateWebhook(r, cfg, provider, r.Header, body, payload) {
		return reply(403, "Invalid signature")
	}
	if err := handle(r, provider, r.Header, payload); err != nil {
		return web.Fail(err)
	}
	return reply(200, "OK")
}

// parse is $request->all(): the JSON body, else a form.
func parse(body []byte) any {
	var v any
	if json.Unmarshal(body, &v) == nil {
		return v
	}
	form := map[string]any{}
	values, _ := url.ParseQuery(string(body))
	for k := range values {
		form[k] = values.Get(k)
	}
	return form
}

// ValidateWebhook reports whether the request is signed by provider. Each provider only checks
// when its secret (or, for SES, SESVerifySignature) is configured, like the PHP handlers.
func ValidateWebhook(ctx context.Context, cfg Config, provider string, header http.Header, body []byte, payload any) bool {
	shared := func(secret string, p webhooksignatures.Provider) bool {
		if secret == "" {
			return true
		}
		return webhooksignatures.WithConfig(webhooksignatures.DefaultConfig()).
			VerifyWith(ctx, p, webhooksignatures.Webhook{Header: header, Body: body}, secret)
	}
	switch provider {
	case "ses":
		_, ok := at(payload, "Type")
		return ok && (!cfg.SESVerifySignature || verifySNS(ctx, payload))
	case "sendgrid":
		return shared(cmp.Or(cfg.SendGridVerificationKey, cfg.SendGridSigningSecret), webhooksignatures.SendGrid)
	case "mailgun":
		return shared(cfg.MailgunSigningKey, webhooksignatures.Mailgun)
	case "resend":
		return shared(cfg.ResendSigningSecret, webhooksignatures.Resend)
	case "postmark":
		return postmarkAuth(cfg, header)
	}
	return false
}

// postmarkAuth is Postmark's HTTP basic auth: open when neither username nor password is set.
func postmarkAuth(cfg Config, header http.Header) bool {
	if cfg.PostmarkUsername == "" && cfg.PostmarkPassword == "" {
		return true
	}
	user, pass, ok := (&http.Request{Header: header}).BasicAuth()
	same := func(a, b string) int { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) }
	return ok && same(user, cfg.PostmarkUsername)&same(pass, cfg.PostmarkPassword) == 1
}

var snsRegion = regexp.MustCompile(`^sns\.[a-z0-9-]+\.amazonaws\.com(\.cn)?$`)

// IsValidCertURL allows only https://sns.<region>.amazonaws.com[.cn].
func IsValidCertURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && snsRegion.MatchString(strings.ToLower(u.Hostname()))
}

// CanonicalMessage is the string SNS signs, field by field in the documented order; ok is false
// for an unknown Type or a missing field.
func CanonicalMessage(payload any) (string, bool) {
	kind, _ := text(payload, "Type")
	var fields []string
	switch kind {
	case "Notification":
		fields = []string{"Message", "MessageId", "Timestamp", "TopicArn", "Type"}
		if _, ok := at(payload, "Subject"); ok {
			fields = []string{"Message", "MessageId", "Subject", "Timestamp", "TopicArn", "Type"}
		}
	case "SubscriptionConfirmation", "UnsubscribeConfirmation":
		fields = []string{"Message", "MessageId", "SubscribeURL", "Timestamp", "Token", "TopicArn", "Type"}
	default:
		return "", false
	}
	var out strings.Builder
	for _, f := range fields {
		v, ok := at(payload, f)
		s, isString := v.(string)
		if !ok || !isString {
			return "", false
		}
		out.WriteString(f + "\n" + s + "\n")
	}
	return out.String(), true
}

// verifySNS is the SNS signature check, kept local as in PHP: no topic pin and no age limit (the
// shared verifier needs a TopicArn and rejects messages older than an hour).
func verifySNS(ctx context.Context, payload any) bool {
	for _, f := range []string{"Type", "Signature", "SignatureVersion", "SigningCertURL", "MessageId", "Timestamp"} {
		if v, _ := text(payload, f); v == "" {
			return false
		}
	}
	certURL, _ := text(payload, "SigningCertURL")
	sig64, _ := text(payload, "Signature")
	version, _ := text(payload, "SignatureVersion")
	canonical, ok := CanonicalMessage(payload)
	signature, err := base64.StdEncoding.DecodeString(sig64)
	if !IsValidCertURL(certURL) || !ok || err != nil {
		return false
	}
	// ponytail: certificate fetched per message; cache it by URL if SNS volume is high.
	res, err := httpclient.Get(ctx, certURL)
	if err != nil || res.Failed() {
		return false
	}
	block, _ := pem.Decode(res.Body)
	if block == nil {
		return false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false
	}
	key, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return false
	}
	if version == "2" {
		sum := sha256.Sum256([]byte(canonical))
		return rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], signature) == nil
	}
	sum := sha1.Sum([]byte(canonical))
	return rsa.VerifyPKCS1v15(key, crypto.SHA1, sum[:], signature) == nil
}

// ---- Payload helpers ----

// at walks maps by key and slices by index.
func at(v any, path ...string) (any, bool) {
	for _, key := range path {
		switch node := v.(type) {
		case map[string]any:
			next, ok := node[key]
			if !ok {
				return nil, false
			}
			v = next
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(node) {
				return nil, false
			}
			v = node[i]
		default:
			return nil, false
		}
	}
	return v, true
}

// text is the string (or number, as text) at path.
func text(v any, path ...string) (string, bool) {
	v, ok := at(v, path...)
	switch s := v.(type) {
	case string:
		return s, ok
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64), ok
	}
	return "", false
}

func textOr(v any, fallback string, path ...string) string {
	if s, ok := text(v, path...); ok {
		return s
	}
	return fallback
}

func parseTime(s string) *time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t
		}
	}
	return nil
}

func fromUnix(v any) *time.Time {
	var seconds float64
	switch n := v.(type) {
	case float64:
		seconds = n
	case string:
		f, err := strconv.ParseFloat(n, 64)
		if err != nil {
			return nil
		}
		seconds = f
	default:
		return nil
	}
	t := time.UnixMilli(int64(seconds * 1000)).UTC()
	return &t
}

func handle(ctx context.Context, provider string, header http.Header, payload any) error {
	switch provider {
	case "ses":
		return ses(ctx, payload)
	case "sendgrid":
		events, ok := payload.([]any)
		if !ok {
			events = []any{payload}
		}
		for _, e := range events {
			if err := sendgrid(ctx, e); err != nil {
				return err
			}
		}
		return nil
	case "postmark":
		return postmark(ctx, payload)
	case "mailgun":
		return mailgun(ctx, payload)
	case "resend":
		return resend(ctx, payload, header.Get("Svix-Id"))
	}
	return nil
}

func recordFor(ctx context.Context, id, wrapped string, kind EventType, provider TrackingProvider, d EventDetails) error {
	log, err := findLog(ctx, id, wrapped)
	if log == nil || err != nil {
		return err
	}
	_, _, err = Record(ctx, log, kind, provider, d)
	return err
}

func ses(ctx context.Context, payload any) error {
	switch kind, _ := text(payload, "Type"); kind {
	case "SubscriptionConfirmation":
		if u, ok := text(payload, "SubscribeURL"); ok {
			_, _ = httpclient.Get(ctx, u) // PHP rescue(): a failed confirmation is ignored
		}
		return nil
	case "Notification":
	default:
		return nil
	}
	var message any = map[string]any{}
	if raw, ok := text(payload, "Message"); ok {
		_ = json.Unmarshal([]byte(raw), &message)
	}
	notification := textOr(message, textOr(message, "", "eventType"), "notificationType")
	messageID, ok := text(message, "mail", "messageId")
	if !ok {
		return nil
	}
	kind, known := map[string]EventType{"Delivery": EventDelivered, "Bounce": EventBounced, "Complaint": EventComplained,
		"Open": EventOpened, "Click": EventClicked, "DeliveryDelay": EventDeferred}[notification]
	if !known {
		return nil
	}
	recipients := map[string][]string{
		"Delivery":  {"delivery", "recipients", "0"},
		"Bounce":    {"bounce", "bouncedRecipients", "0", "emailAddress"},
		"Complaint": {"complaint", "complainedRecipients", "0", "emailAddress"},
		"Open":      {"open", "recipients", "0"},
		"Click":     {"click", "recipients", "0"},
	}
	d := EventDetails{Payload: message, ProviderEventID: textOr(payload, "", "MessageId"),
		OccurredAt: parseTime(textOr(message, "", "mail", "timestamp"))}
	if path, ok := recipients[notification]; ok {
		d.Recipient = textOr(message, "", path...)
	}
	if notification == "Bounce" {
		d.BounceType = textOr(message, "Undetermined", "bounce", "bounceType") + "/" + textOr(message, "Undetermined", "bounce", "bounceSubType")
	}
	return recordFor(ctx, messageID, "<"+messageID+">", kind, ProviderSES, d)
}

func sendgrid(ctx context.Context, e any) error {
	messageID, ok := text(e, "sg_message_id")
	if !ok {
		return nil
	}
	// sg_message_id carries a filter suffix after the first dot.
	messageID, _, _ = strings.Cut(messageID, ".")
	kind, known := map[string]EventType{"delivered": EventDelivered, "bounce": EventBounced, "dropped": EventBounced,
		"spamreport": EventComplained, "open": EventOpened, "click": EventClicked, "deferred": EventDeferred}[textOr(e, "", "event")]
	if !known {
		return nil
	}
	timestamp, _ := at(e, "timestamp")
	return recordFor(ctx, messageID, "<"+messageID+">", kind, ProviderSendGrid, EventDetails{
		Payload: e, Recipient: textOr(e, "", "email"), URL: textOr(e, "", "url"), BounceType: textOr(e, "", "type"),
		OccurredAt: fromUnix(timestamp), ProviderEventID: textOr(e, "", "sg_event_id"),
	})
}

func postmark(ctx context.Context, payload any) error {
	recordType := textOr(payload, "", "RecordType")
	messageID, ok := text(payload, "MessageID")
	if !ok {
		return nil
	}
	timeFields := map[string]string{"Delivery": "DeliveredAt", "Bounce": "BouncedAt", "SpamComplaint": "BouncedAt",
		"Open": "ReceivedAt", "Click": "ReceivedAt"}
	kind, known := map[string]EventType{"Delivery": EventDelivered, "Bounce": EventBounced, "SpamComplaint": EventComplained,
		"Open": EventOpened, "Click": EventClicked}[recordType]
	if !known {
		return nil
	}
	d := EventDetails{
		Payload: payload, Recipient: textOr(payload, textOr(payload, "", "Email"), "Recipient"),
		URL: textOr(payload, "", "OriginalLink"), OccurredAt: parseTime(textOr(payload, "", timeFields[recordType])),
		ProviderEventID: messageID + "-" + recordType,
	}
	if recordType == "Bounce" {
		d.BounceType = textOr(payload, "Unknown", "Type") + "/" + textOr(payload, "0", "TypeCode")
	}
	return recordFor(ctx, messageID, "<"+messageID+"@>", kind, ProviderPostmark, d)
}

func mailgun(ctx context.Context, payload any) error {
	data, ok := at(payload, "event-data")
	if !ok {
		data = payload
	}
	name := textOr(data, "", "event")
	messageID := textOr(data, textOr(data, "", "message-id"), "message", "headers", "message-id")
	if messageID == "" {
		return nil
	}
	kind, known := map[string]EventType{"delivered": EventDelivered, "failed": EventBounced, "rejected": EventBounced,
		"complained": EventComplained, "opened": EventOpened, "clicked": EventClicked}[name]
	if !known {
		return nil
	}
	timestamp, _ := at(data, "timestamp")
	d := EventDetails{Payload: data, Recipient: textOr(data, "", "recipient"), URL: textOr(data, "", "url"),
		OccurredAt: fromUnix(timestamp), ProviderEventID: textOr(data, "", "id")}
	if name == "failed" {
		d.BounceType = textOr(data, "permanent", "severity") + "/" + textOr(data, "unknown", "reason")
	}
	return recordFor(ctx, messageID, "<"+messageID+">", kind, ProviderMailgun, d)
}

func resend(ctx context.Context, payload any, svixID string) error {
	name := textOr(payload, "", "type")
	data, ok := at(payload, "data")
	if !ok {
		data = map[string]any{}
	}
	emailID, ok := text(data, "email_id")
	if !ok {
		return nil
	}
	kind, known := map[string]EventType{"email.delivered": EventDelivered, "email.bounced": EventBounced,
		"email.complained": EventComplained, "email.opened": EventOpened, "email.clicked": EventClicked,
		"email.delivery_delayed": EventDeferred}[name]
	if !known {
		return nil
	}
	d := EventDetails{Payload: data, Recipient: textOr(data, "", "to", "0"), URL: textOr(data, "", "click", "link"),
		OccurredAt: parseTime(textOr(data, "", "created_at")), ProviderEventID: svixID}
	if name == "email.bounced" {
		d.BounceType = textOr(data, "unknown", "bounce_type")
	}
	return recordFor(ctx, emailID, "<"+emailID+">", kind, ProviderResend, d)
}
