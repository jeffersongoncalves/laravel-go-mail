package laravelmail

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"uuid"

	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/model"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// ---- Signing and HTML rewriting ----

func signingKey(ctx context.Context) string {
	return cmp.Or(settings(ctx).PixelSigningKey, config.From(ctx).App.Key)
}

func mac(key, data string) []byte {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(data))
	return h.Sum(nil)
}

// Sign is hash_hmac('sha256', data, LARAVEL_MAIL_PIXEL_SIGNING_KEY ?? APP_KEY), hex.
func Sign(ctx context.Context, data string) string {
	return hex.EncodeToString(mac(signingKey(ctx), data))
}

// VerifySignature is a constant-time check of a Sign signature.
func VerifySignature(ctx context.Context, data, signature string) bool {
	tag, err := hex.DecodeString(signature)
	return err == nil && hmac.Equal(tag, mac(signingKey(ctx), data))
}

func pixelPrefix(ctx context.Context) string {
	return strings.Trim(settings(ctx).PixelRoutePrefix, "/")
}

// PixelURL is {APP_URL}/mail/t/pixel/{id}?sig=...
func PixelURL(ctx context.Context, mailLogID string) string {
	return urls.To(ctx, "/"+pixelPrefix(ctx)+"/pixel/"+mailLogID+"?sig="+Sign(ctx, mailLogID))
}

// ClickURL is {APP_URL}/mail/t/click/{id}?url=<base64>&sig=...
func ClickURL(ctx context.Context, mailLogID, original string) string {
	encoded := url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(original)))
	return urls.To(ctx, "/"+pixelPrefix(ctx)+"/click/"+mailLogID+"?url="+encoded+"&sig="+Sign(ctx, mailLogID+original))
}

// InjectPixel adds the 1x1 pixel before </body> (or at the end).
func InjectPixel(ctx context.Context, html, mailLogID string) string {
	tag := `<img src="` + Escape(PixelURL(ctx, mailLogID)) + `" width="1" height="1" alt="" style="display:none;width:1px;height:1px;border:0;" />`
	if at := strings.Index(strings.ToLower(html), "</body>"); at >= 0 {
		return html[:at] + tag + html[at:]
	}
	return html + tag
}

var link = regexp.MustCompile(`(?i)<a\b([^>]*)\bhref\s*=\s*(?:"([^"']+)"|'([^"']+)')`)

// RewriteLinks points every <a href> at the click route, except anchors, mailto:/tel:/sms:/
// javascript:/data:/vbscript: and links already rewritten.
func RewriteLinks(ctx context.Context, html, mailLogID string) string {
	return link.ReplaceAllStringFunc(html, func(match string) string {
		groups := link.FindStringSubmatch(match)
		quote, target := `"`, groups[2]
		if target == "" {
			quote, target = `'`, groups[3]
		}
		if shouldSkip(ctx, target) {
			return match
		}
		return "<a" + groups[1] + "href=" + quote + Escape(ClickURL(ctx, mailLogID, target)) + quote
	})
}

var schemePattern = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.\-]*):`)

func scheme(target string) string {
	if m := schemePattern.FindStringSubmatch(target); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}

func shouldSkip(ctx context.Context, target string) bool {
	return strings.HasPrefix(target, "#") ||
		slices.Contains([]string{"mailto", "tel", "sms", "javascript", "data", "vbscript"}, scheme(target)) ||
		strings.Contains(target, pixelPrefix(ctx)+"/click/")
}

// IsURLSafe allows only absolute http/https URLs (no //host), so the click route isn't an open
// redirect.
func IsURLSafe(target string) bool {
	s := scheme(target)
	return !strings.HasPrefix(target, "//") && (s == "http" || s == "https")
}

// ---- Events ----

// MailEvent is the payload of the Mail* events.
type MailEvent struct {
	MailLog       MailLog
	TrackingEvent MailTrackingEvent
}

type (
	MailDelivered  MailEvent // a provider reported the email delivered
	MailBounced    MailEvent // a provider reported a bounce
	MailComplained MailEvent // the recipient marked it as spam
	MailOpened     MailEvent // the tracking pixel loaded or the provider saw an open
	MailClicked    MailEvent // a tracked link was clicked
	MailDeferred   MailEvent // delivery was delayed
)

// ---- Recorder ----

// EventDetails are the optional parts of a tracking event.
type EventDetails struct {
	Payload         any
	Recipient       string
	URL             string
	BounceType      string
	OccurredAt      *time.Time
	ProviderEventID string
}

// Record records a tracking event once (PHP TrackingEventRecorder::record): the same
// ProviderEventID, or the same log/type/provider/time, returns the stored one and does nothing
// else. A new event moves the log to delivered/bounced/complained and dispatches its Mail*
// event. Returns the event and whether it was new.
func Record(ctx context.Context, log *MailLog, kind EventType, provider TrackingProvider, d EventDetails) (MailTrackingEvent, bool, error) {
	q := model.Query[MailTrackingEvent]()
	if d.ProviderEventID != "" {
		q = q.WhereEq("provider_event_id", d.ProviderEventID)
	} else {
		q = q.WhereEq("mail_log_id", log.ID).WhereEq("type", kind).WhereEq("provider", provider)
		if d.OccurredAt != nil {
			q = q.WhereEq("occurred_at", *d.OccurredAt)
		} else {
			q = q.WhereNull("occurred_at")
		}
	}
	if existing, err := first(ctx, q); existing != nil || err != nil {
		return deref(existing), false, err
	}
	e := MailTrackingEvent{
		MailLogID: log.ID, Type: kind, Provider: provider, ProviderEventID: ptr(d.ProviderEventID),
		Payload: &db.JSON[any]{V: d.Payload}, Recipient: ptr(d.Recipient), URL: ptr(d.URL),
		BounceType: ptr(d.BounceType), OccurredAt: d.OccurredAt, CreatedAt: time.Now(),
	}
	if err := model.Create(ctx, &e); err != nil {
		return e, false, err
	}
	status := map[EventType]MailStatus{EventDelivered: StatusDelivered, EventBounced: StatusBounced, EventComplained: StatusComplained}[kind]
	if status != "" {
		if err := model.Update(ctx, log, db.Values{"status": status}); err != nil {
			return e, true, err
		}
	}
	payload := MailEvent{MailLog: *log, TrackingEvent: e}
	var dispatched any
	switch kind {
	case EventDelivered:
		dispatched = MailDelivered(payload)
	case EventBounced:
		dispatched = MailBounced(payload)
	case EventComplained:
		dispatched = MailComplained(payload)
	case EventOpened:
		dispatched = MailOpened(payload)
	case EventClicked:
		dispatched = MailClicked(payload)
	default:
		dispatched = MailDeferred(payload)
	}
	return e, true, event.Dispatch(ctx, dispatched)
}

// ---- Auto-suppression (PHP AddToSuppressionList) ----

func suppress(ctx context.Context, e MailEvent, reason SuppressionReason) error {
	recipient := deref(e.TrackingEvent.Recipient)
	if recipient == "" {
		return nil
	}
	var tenant string
	if settings(ctx).TenantEnabled {
		tenant = deref(e.MailLog.TenantID)
	}
	if exists, err := suppressionQuery(recipient, tenant).Exists(ctx); exists || err != nil {
		return err
	}
	return model.Create(ctx, &MailSuppression{
		Email: recipient, Reason: reason, Provider: ptr(string(e.TrackingEvent.Provider)),
		MailLogID: &e.MailLog.ID, SuppressedAt: time.Now(), TenantID: ptr(tenant),
	})
}

func suppressBounce(ctx context.Context, e MailBounced) error {
	cfg := settings(ctx)
	if !cfg.SuppressionEnabled || !cfg.AutoSuppressHardBounces || !e.TrackingEvent.IsHardBounce() {
		return nil
	}
	return suppress(ctx, MailEvent(e), ReasonHardBounce)
}

func suppressComplaint(ctx context.Context, e MailComplained) error {
	cfg := settings(ctx)
	if !cfg.SuppressionEnabled || !cfg.AutoSuppressComplaints {
		return nil
	}
	return suppress(ctx, MailEvent(e), ReasonComplaint)
}

// ---- Routes ----

var transparentGIF = []byte{
	0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00, 0x00,
	0xff, 0xff, 0xff, 0x21, 0xf9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x01, 0x00, 0x00, 0x02, 0x01, 0x44, 0x00, 0x3b,
}

func recordPixel(r *web.Request, id string, kind EventType, target string) error {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil
	}
	log, err := find[MailLog](r, parsed)
	if log == nil || err != nil {
		return err
	}
	now := time.Now()
	_, _, err = Record(r, log, kind, ProviderPixel, EventDetails{
		Payload:    map[string]any{"ip": r.IP(), "user_agent": r.Header.Get("User-Agent")},
		URL:        target,
		OccurredAt: &now,
	})
	return err
}

// Pixel is GET /mail/t/pixel/{id}?sig=: always the transparent GIF; a valid signature records
// an open.
func Pixel(r *web.Request) *web.Response {
	id := r.PathValue("id")
	if settings(r).PixelOpenTracking && VerifySignature(r, id, r.URL.Query().Get("sig")) {
		if err := recordPixel(r, id, EventOpened, ""); err != nil {
			return web.Fail(err)
		}
	}
	res := &web.Response{Body: transparentGIF, Header: http.Header{}}
	return res.WithHeader("Content-Type", "image/gif").
		WithHeader("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0").
		WithHeader("Pragma", "no-cache").
		WithHeader("Expires", "Thu, 01 Jan 1970 00:00:00 GMT")
}

// Click is GET /mail/t/click/{id}?url=&sig=: records a click and redirects. 404 when click
// tracking is off, 400 for a bad or unsafe URL, 403 for a bad signature.
func Click(r *web.Request) *web.Response {
	id := r.PathValue("id")
	if !settings(r).PixelClickTracking {
		return web.Abort(404)
	}
	query := r.URL.Query()
	encoded, signature := query.Get("url"), query.Get("sig")
	if !query.Has("url") || !query.Has("sig") {
		return web.Abort(403)
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return web.Abort(400)
	}
	original := string(raw)
	if !VerifySignature(r, id+original, signature) {
		return web.Abort(403)
	}
	if !IsURLSafe(original) {
		return web.Abort(400)
	}
	if err := recordPixel(r, id, EventClicked, original); err != nil {
		return web.Fail(err)
	}
	return web.Redirect(original)
}
