package laravelmail_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/eventtest"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mailtest"
	"go.laravel.com/model"

	laravelmail "github.com/jeffersongoncalves/laravel-go-mail"
)

func newApp(t *testing.T, env map[string]string) *laraveltest.Client {
	t.Helper()
	vars := map[string]string{
		"DATABASE_URL":          "sqlite::memory:",
		"APP_URL":               "http://example.com", // the test client host: signed URLs cover it
		"APP_AVAILABLE_LOCALES": "en,pt_BR",
	}
	maps.Copy(vars, env)
	return laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{laravelmail.New()},
	}, laraveltest.Env(vars), laraveltest.RefreshDatabase, laraveltest.FakeDisk("local"))
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func addresses(email string) laravelmail.Addresses {
	return &db.JSON[[]laravelmail.MailAddress]{V: []laravelmail.MailAddress{{Email: email}}}
}

func str(s string) *string { return &s }

func mailLog(t *testing.T, ctx context.Context, providerMessageID string) laravelmail.MailLog {
	t.Helper()
	l := laravelmail.MailLog{
		Mailer: str("smtp"), Subject: str("Hello"), To: addresses("user@example.com"),
		HTMLBody: str("<p>Hello</p>"), Status: laravelmail.StatusSent, ProviderMessageID: str(providerMessageID),
	}
	check(t, model.Create(ctx, &l))
	return l
}

func welcome(t *testing.T, ctx context.Context, key string) laravelmail.MailTemplate {
	t.Helper()
	tpl := laravelmail.MailTemplate{
		Key: key, Name: "Welcome",
		Subject:   laravelmail.Translations{"en": "Welcome {{ $name }}", "pt_BR": "Bem-vindo {{ $name }}"},
		HTMLBody:  laravelmail.Translations{"en": "<p>Hello {{ $name }}</p>", "pt_BR": "<p>Olá {{ $name }}</p>"},
		TextBody:  &laravelmail.Translations{"en": "Hello {{ $name }}"},
		Variables: &db.JSON[[]laravelmail.TemplateVariable]{V: []laravelmail.TemplateVariable{{Name: "name", Type: "string", Example: "World"}}},
	}
	check(t, model.Create(ctx, &tpl))
	return tpl
}

func fresh(t *testing.T, ctx context.Context, l laravelmail.MailLog) laravelmail.MailLog {
	t.Helper()
	return must[laravelmail.MailLog](t)(model.Find[laravelmail.MailLog](ctx, l.ID))
}

func events(t *testing.T, ctx context.Context, l laravelmail.MailLog) []laravelmail.MailTrackingEvent {
	t.Helper()
	return must[[]laravelmail.MailTrackingEvent](t)(l.TrackingEvents(ctx))
}

func local(u string) string { return strings.TrimPrefix(u, "http://example.com") }

func count[T any](t *testing.T, ctx context.Context) int {
	t.Helper()
	return must[int](t)(model.Query[T]().Count(ctx))
}

func ofType(e []laravelmail.MailTrackingEvent, kind laravelmail.EventType) laravelmail.MailTrackingEvent {
	for _, x := range e {
		if x.Type == kind {
			return x
		}
	}
	return laravelmail.MailTrackingEvent{}
}

func header(email *mail.Email, name string) string { return email.Headers[name] }

// ---- Logging ----

func TestLogsASentEmailWithAddressesBodiesAndHeaders(t *testing.T) {
	client := newApp(t, nil)
	ctx, mails := client.Context(), mailtest.New(client)
	msg := mail.Message{
		Subject: "Order shipped", From: mail.Addr("shop@example.com", "Shop"),
		CC: []mail.Address{mail.Addr("cc@example.com")}, BCC: []mail.Address{mail.Addr("bcc@example.com")},
		HTML: "<p>Shipped</p>", Text: "Shipped", Headers: map[string]string{"X-Custom": "yes"},
	}
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("ann@example.com", "Ann")).Send(ctx, msg))
	mails.AssertSentTimes[mail.Message](1)
	sent := mails.Sent[mail.Message]()[0]
	if header(sent.Email, "X-LaravelMail-ID") != d.Log.ID.String() {
		t.Errorf("headers = %v", sent.Headers)
	}
	l := fresh(t, ctx, *d.Log)
	if l.Status != laravelmail.StatusSent || *l.Subject != "Order shipped" {
		t.Errorf("log = %+v", l)
	}
	if l.To.V[0] != (laravelmail.MailAddress{Email: "ann@example.com", Name: "Ann"}) || l.From.V[0].Name != "Shop" {
		t.Errorf("to = %v, from = %v", l.To.V, l.From.V)
	}
	if l.CC.V[0].Email != "cc@example.com" || l.BCC.V[0].Email != "bcc@example.com" || l.ReplyTo != nil {
		t.Errorf("cc = %v, bcc = %v, reply-to = %v", l.CC, l.BCC, l.ReplyTo)
	}
	if *l.HTMLBody != "<p>Shipped</p>" || *l.TextBody != "Shipped" {
		t.Errorf("bodies = %q %q", *l.HTMLBody, *l.TextBody)
	}
	if l.Headers.V["X-Custom"] != "yes" || l.Headers.V["X-LaravelMail-ID"] == "" {
		t.Errorf("headers = %v", l.Headers.V)
	}
	if l.Mailer == nil || *l.Mailer != "log" {
		t.Errorf("mailer = %v", l.Mailer)
	}
}

func TestDoesNotStoreBodiesWhenDisabled(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_STORE_HTML": "false", "LARAVEL_MAIL_STORE_TEXT": "false"})
	ctx := client.Context()
	mailtest.New(client)
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).Send(ctx, mail.Message{HTML: "<p>x</p>", Text: "x"}))
	if l := fresh(t, ctx, *d.Log); l.HTMLBody != nil || l.TextBody != nil {
		t.Errorf("bodies stored: %v %v", l.HTMLBody, l.TextBody)
	}
}

func TestDoesNotLogWhenLoggingIsDisabled(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_LOGGING_ENABLED": "false"})
	ctx, mails := client.Context(), mailtest.New(client)
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).Send(ctx, mail.Message{Text: "x"}))
	if !d.Sent() || d.Log != nil {
		t.Errorf("delivery = %+v", d)
	}
	mails.AssertSentTimes[mail.Message](1)
	if _, ok := mails.Sent[mail.Message]()[0].Headers["X-LaravelMail-ID"]; ok {
		t.Error("tagged without logging")
	}
	if n := count[laravelmail.MailLog](t, ctx); n != 0 {
		t.Errorf("logs = %d", n)
	}
}

func TestRecordsMetadataTenantAndModel(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_TENANT_ENABLED": "true"})
	ctx := client.Context()
	mailtest.New(client)
	order := uuid.NewV7()
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).Tenant("acme").Metadata("order", 42).
		ForModel("App\\Models\\Order", order).Send(ctx, mail.Message{Text: "x"}))
	l := fresh(t, ctx, *d.Log)
	if *l.TenantID != "acme" || l.Meta("order") != float64(42) {
		t.Errorf("tenant = %v, meta = %v", *l.TenantID, l.Meta("order"))
	}
	if logs := must[[]laravelmail.MailLog](t)(laravelmail.LogsFor(ctx, "App\\Models\\Order", order)); len(logs) != 1 {
		t.Errorf("logs for the model = %d", len(logs))
	}
}

func TestStoresAttachmentMetadataAndFilesWhenEnabled(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_STORE_ATTACHMENT_FILES": "true"})
	ctx := client.Context()
	mailtest.New(client)
	msg := mail.Message{Text: "x", Attachments: []mail.Attachment{mail.AttachData([]byte("hello"), "a.txt")}}
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).Send(ctx, msg))
	a := fresh(t, ctx, *d.Log).Attachments.V[0]
	if a.Filename != "a.txt" || a.Size != 5 || a.Disk != "local" {
		t.Errorf("attachment = %+v", a)
	}
	if !strings.HasPrefix(a.Path, "mail-attachments/") || !strings.HasSuffix(a.Path, "_a.txt") {
		t.Errorf("path = %s", a.Path)
	}
	client.Disk("local").AssertContents(a.Path, "hello")
}

func TestKeepsOnlyAttachmentMetadataByDefault(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	mailtest.New(client)
	msg := mail.Message{Text: "x", Attachments: []mail.Attachment{mail.AttachData([]byte("hello"), "a.txt")}}
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).Send(ctx, msg))
	if a := fresh(t, ctx, *d.Log).Attachments.V[0]; a.Path != "" || a.Disk != "" {
		t.Errorf("attachment = %+v", a)
	}
}

func TestRecordsCampaignTagsOnlyWhenEnabled(t *testing.T) {
	for _, on := range []bool{true, false} {
		client := newApp(t, map[string]string{"LARAVEL_MAIL_CAMPAIGNS_ENABLED": strconv.FormatBool(on)})
		ctx := client.Context()
		mailtest.New(client)
		msg := mail.Message{Text: "x", Tags: map[string]string{"campaign": "black-friday", "segment": "vip"}}
		d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).Send(ctx, msg))
		l := fresh(t, ctx, *d.Log)
		if on && !slices.Equal(l.Tags.V, []string{"black-friday", "vip"}) || !on && l.Tags != nil {
			t.Errorf("campaigns %v: tags = %v", on, l.Tags)
		}
	}
}

// ---- Suppression ----

func TestBlocksSendingToASuppressedAddress(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_SUPPRESSION_ENABLED": "true"})
	ctx, mails := client.Context(), mailtest.New(client)
	must[laravelmail.MailSuppression](t)(laravelmail.Suppress(ctx, "blocked@example.com", ""))
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("blocked@example.com")).Send(ctx, mail.Message{Text: "x"}))
	if !d.Suppressed || d.Sent() {
		t.Errorf("delivery = %+v", d)
	}
	mails.AssertNothingSent()
	if d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("ok@example.com")).Send(ctx, mail.Message{Text: "x"})); !d.Sent() {
		t.Error("not sent")
	}
	mails.AssertSentTimes[mail.Message](1)
}

func TestIgnoresTheListWhenSuppressionIsDisabled(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	mailtest.New(client)
	must[laravelmail.MailSuppression](t)(laravelmail.Suppress(ctx, "blocked@example.com", ""))
	if d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("blocked@example.com")).Send(ctx, mail.Message{Text: "x"})); !d.Sent() {
		t.Error("suppressed with suppression off")
	}
}

func record(t *testing.T, ctx context.Context, l *laravelmail.MailLog, kind laravelmail.EventType, p laravelmail.TrackingProvider, d laravelmail.EventDetails) bool {
	t.Helper()
	_, created, err := laravelmail.Record(ctx, l, kind, p, d)
	check(t, err)
	return created
}

func suppression(t *testing.T, ctx context.Context, email string) laravelmail.MailSuppression {
	t.Helper()
	return must[laravelmail.MailSuppression](t)(model.Query[laravelmail.MailSuppression]().WhereEq("email", email).First(ctx))
}

func TestAutoSuppressesHardBouncesAndComplaintsOnce(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_SUPPRESSION_ENABLED": "true"})
	ctx := client.Context()
	l := mailLog(t, ctx, "m-1")
	bounce := func(kind, id string) laravelmail.EventDetails {
		return laravelmail.EventDetails{Recipient: "user@example.com", BounceType: kind, ProviderEventID: id}
	}
	record(t, ctx, &l, laravelmail.EventBounced, laravelmail.ProviderSES, bounce("Transient/General", "e1"))
	if n := count[laravelmail.MailSuppression](t, ctx); n != 0 {
		t.Fatalf("soft bounce suppressed: %d", n)
	}
	record(t, ctx, &l, laravelmail.EventBounced, laravelmail.ProviderSES, bounce("Permanent/General", "e2"))
	row := suppression(t, ctx, "user@example.com")
	if row.Reason != laravelmail.ReasonHardBounce || *row.Provider != "ses" || *row.MailLogID != l.ID {
		t.Errorf("row = %+v", row)
	}
	record(t, ctx, &l, laravelmail.EventComplained, laravelmail.ProviderSES,
		laravelmail.EventDetails{Recipient: "user@example.com", ProviderEventID: "e3"})
	if n := count[laravelmail.MailSuppression](t, ctx); n != 1 {
		t.Errorf("suppressions = %d", n)
	}
}

func TestAutoSuppressesComplaints(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_SUPPRESSION_ENABLED": "true"})
	ctx := client.Context()
	l := mailLog(t, ctx, "m-1")
	record(t, ctx, &l, laravelmail.EventComplained, laravelmail.ProviderPostmark, laravelmail.EventDetails{Recipient: "angry@example.com"})
	if row := suppression(t, ctx, "angry@example.com"); row.Reason != laravelmail.ReasonComplaint {
		t.Errorf("row = %+v", row)
	}
}

func TestUnsuppressCommandRemovesOrWarns(t *testing.T) {
	client := newApp(t, nil)
	must[laravelmail.MailSuppression](t)(laravelmail.Suppress(client.Context(), "x@example.com", ""))
	client.Command("mail:unsuppress x@example.com").AssertSuccessful().
		AssertErrorOutputContains("Removed x@example.com from the suppression list.")
	client.Command("mail:unsuppress x@example.com").AssertSuccessful().
		AssertErrorOutputContains("Email x@example.com was not found in the suppression list.")
}

// ---- Tracking events ----

func TestRecordsAnEventOnceMovesTheStatusAndDispatches(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	fake := eventtest.New(client, eventtest.Only(laravelmail.MailDelivered{}))
	l := mailLog(t, ctx, "m-1")
	d := laravelmail.EventDetails{ProviderEventID: "evt-1"}
	if !record(t, ctx, &l, laravelmail.EventDelivered, laravelmail.ProviderMailgun, d) {
		t.Error("not created")
	}
	if record(t, ctx, &l, laravelmail.EventDelivered, laravelmail.ProviderMailgun, d) {
		t.Error("recorded twice")
	}
	if fresh(t, ctx, l).Status != laravelmail.StatusDelivered || count[laravelmail.MailTrackingEvent](t, ctx) != 1 {
		t.Error("status or count")
	}
	fake.AssertDispatchedTimes[laravelmail.MailDelivered](1)
}

func TestDispatchesOneEventPerType(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	fake := eventtest.New(client, eventtest.Only(laravelmail.MailBounced{}, laravelmail.MailComplained{},
		laravelmail.MailOpened{}, laravelmail.MailClicked{}, laravelmail.MailDeferred{}))
	l := mailLog(t, ctx, "m-1")
	for _, kind := range []laravelmail.EventType{laravelmail.EventBounced, laravelmail.EventComplained,
		laravelmail.EventOpened, laravelmail.EventClicked, laravelmail.EventDeferred} {
		record(t, ctx, &l, kind, laravelmail.ProviderResend, laravelmail.EventDetails{ProviderEventID: "e-" + string(kind)})
	}
	fake.AssertDispatchedTimes[laravelmail.MailBounced](1)
	fake.AssertDispatchedTimes[laravelmail.MailComplained](1)
	fake.AssertDispatchedTimes[laravelmail.MailOpened](1)
	fake.AssertDispatchedTimes[laravelmail.MailClicked](1)
	fake.AssertDispatchedTimes[laravelmail.MailDeferred](1)
	if n := len(events(t, ctx, l)); n != 5 {
		t.Errorf("events = %d", n)
	}
	// Opens, clicks and deferrals don't move the status.
	if s := fresh(t, ctx, l).Status; s != laravelmail.StatusComplained {
		t.Errorf("status = %s", s)
	}
}

// ---- Pixel tracker ----

func TestPixelTrackerRewritesHTML(t *testing.T) {
	ctx := newApp(t, nil).Context()
	html := laravelmail.InjectPixel(ctx, "<html><BODY><p>Hi</p></BODY></html>", "abc")
	if !strings.Contains(html, `<img src="http://example.com/mail/t/pixel/abc?sig=`) || strings.Index(html, "<img") > strings.Index(html, "</BODY>") {
		t.Errorf("html = %s", html)
	}
	if !strings.HasSuffix(laravelmail.InjectPixel(ctx, "<p>Hi</p>", "abc"), `border:0;" />`) {
		t.Error("appended")
	}
	links := laravelmail.RewriteLinks(ctx, `<a href="https://acme.test/a?x=1&y=2">A</a> <a class="b" href='http://acme.test/b'>B</a>
		<a href="mailto:a@b.c">m</a><a href="tel:123">t</a><a href="#top">h</a>
		<a href="javascript:alert(1)">j</a><a href="http://example.com/mail/t/click/abc?url=x">done</a>`, "abc")
	if n := strings.Count(links, "/mail/t/click/abc?url="); n != 3 {
		t.Errorf("rewritten = %d: %s", n, links)
	}
	if !strings.Contains(links, `<a class="b" href='http://example.com/mail/t/click/abc?url=`) || !strings.Contains(links, "&amp;sig=") {
		t.Errorf("links = %s", links)
	}
	for _, kept := range []string{`href="mailto:a@b.c"`, `href="tel:123"`, `href="#top"`, `href="javascript:alert(1)"`} {
		if !strings.Contains(links, kept) {
			t.Errorf("rewrote %s", kept)
		}
	}
}

func TestPixelTrackerSignsURLs(t *testing.T) {
	ctx := newApp(t, nil).Context()
	if u := laravelmail.PixelURL(ctx, "abc"); u != "http://example.com/mail/t/pixel/abc?sig="+laravelmail.Sign(ctx, "abc") {
		t.Errorf("pixel url = %s", u)
	}
	if !laravelmail.VerifySignature(ctx, "abc", laravelmail.Sign(ctx, "abc")) ||
		laravelmail.VerifySignature(ctx, "abc", "deadbeef") || laravelmail.VerifySignature(ctx, "abc", "not-hex") {
		t.Error("verify")
	}
	click := laravelmail.ClickURL(ctx, "abc", "https://acme.test/?a=1")
	if !strings.Contains(click, "url="+url.QueryEscape(base64.StdEncoding.EncodeToString([]byte("https://acme.test/?a=1")))) ||
		!strings.HasSuffix(click, "sig="+laravelmail.Sign(ctx, "abchttps://acme.test/?a=1")) {
		t.Errorf("click url = %s", click)
	}
	if !laravelmail.IsURLSafe("https://acme.test") || !laravelmail.IsURLSafe("HTTP://acme.test") {
		t.Error("safe")
	}
	for _, unsafe := range []string{"//evil.test", "javascript:alert(1)", "ftp://x", "data:text/html,x", "/relative"} {
		if laravelmail.IsURLSafe(unsafe) {
			t.Errorf("%s is safe", unsafe)
		}
	}
}

func TestSigningKeyOverridesTheAppKey(t *testing.T) {
	withAppKey := laravelmail.Sign(newApp(t, nil).Context(), "abc")
	withKey := laravelmail.Sign(newApp(t, map[string]string{"LARAVEL_MAIL_PIXEL_SIGNING_KEY": "secret"}).Context(), "abc")
	h := hmac.New(sha256.New, []byte("secret"))
	h.Write([]byte("abc"))
	if withKey != hex.EncodeToString(h.Sum(nil)) || withKey == withAppKey {
		t.Errorf("signatures = %s %s", withKey, withAppKey)
	}
}

func TestInjectsThePixelAndRewritesLinksWhenSending(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_PIXEL_OPEN_TRACKING": "true", "LARAVEL_MAIL_PIXEL_CLICK_TRACKING": "true"})
	ctx, mails := client.Context(), mailtest.New(client)
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).
		Send(ctx, mail.Message{HTML: `<html><body><a href="https://acme.test">Go</a></body></html>`}))
	html := mails.Sent[mail.Message]()[0].HTML
	if !strings.Contains(html, "/mail/t/pixel/"+d.Log.ID.String()+"?sig=") || !strings.Contains(html, "/mail/t/click/"+d.Log.ID.String()+"?url=") {
		t.Errorf("html = %s", html)
	}
	if *fresh(t, ctx, *d.Log).HTMLBody != html {
		t.Error("logged body differs from the sent one")
	}
	must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).Send(ctx, mail.Message{Text: "plain"}))
	if mails.Sent[mail.Message]()[1].HTML != "" {
		t.Error("plain email got HTML")
	}
}

func TestLeavesHTMLAloneWhenTrackingIsOff(t *testing.T) {
	client := newApp(t, nil)
	ctx, mails := client.Context(), mailtest.New(client)
	html := `<a href="https://acme.test">Go</a>`
	must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).Send(ctx, mail.Message{HTML: html}))
	if got := mails.Sent[mail.Message]()[0].HTML; got != html {
		t.Errorf("html = %s", got)
	}
}

func TestPixelRouteServesAGIFAndRecordsOpens(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_PIXEL_OPEN_TRACKING": "true"})
	ctx := client.Context()
	l := mailLog(t, ctx, "m-1")
	res := client.WithHeader("User-Agent", "Mail/1.0").Get(local(laravelmail.PixelURL(ctx, l.ID.String())))
	res.AssertOK().AssertHeader("Content-Type", "image/gif")
	if len(res.Body) != 42 {
		t.Errorf("gif = %d bytes", len(res.Body))
	}
	client.Get("/mail/t/pixel/" + l.ID.String() + "?sig=bad").AssertOK()
	client.Get("/mail/t/pixel/" + uuid.NewV7().String() + "?sig=x").AssertOK()
	e := events(t, ctx, l)
	if len(e) != 1 || e[0].Type != laravelmail.EventOpened || e[0].Provider != laravelmail.ProviderPixel {
		t.Fatalf("events = %+v", e)
	}
	if ua := e[0].Payload.V.(map[string]any)["user_agent"]; ua != "Mail/1.0" {
		t.Errorf("user agent = %v", ua)
	}
}

func TestClickRouteRecordsAndRedirects(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_PIXEL_CLICK_TRACKING": "true"})
	ctx := client.Context()
	l := mailLog(t, ctx, "m-1")
	id := l.ID.String()
	client.WithoutRedirects().Get(local(laravelmail.ClickURL(ctx, id, "https://acme.test/page"))).AssertRedirect("https://acme.test/page")
	enc := func(s string) string { return url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(s))) }
	client.Get("/mail/t/click/" + id + "?url=" + enc("https://acme.test/page") + "&sig=bad").AssertForbidden()
	client.Get("/mail/t/click/" + id + "?url=" + enc("javascript:alert(1)") + "&sig=" + laravelmail.Sign(ctx, id+"javascript:alert(1)")).AssertBadRequest()
	client.Get("/mail/t/click/" + id + "?url=%25%25%25&sig=x").AssertBadRequest()
	client.Get("/mail/t/click/" + id).AssertForbidden()
	e := events(t, ctx, l)
	if len(e) != 1 || e[0].Type != laravelmail.EventClicked || *e[0].URL != "https://acme.test/page" {
		t.Errorf("events = %+v", e)
	}
}

func TestClickRouteIs404WhenClickTrackingIsOff(t *testing.T) {
	newApp(t, nil).Get("/mail/t/click/" + uuid.NewV7().String() + "?url=x&sig=y").AssertNotFound()
}

// ---- Webhooks ----

func trackingApp(t *testing.T, extra map[string]string) *laraveltest.Client {
	t.Helper()
	env := map[string]string{"LARAVEL_MAIL_TRACKING_ENABLED": "true"}
	for _, p := range []string{"SES", "SENDGRID", "POSTMARK", "MAILGUN", "RESEND"} {
		env["LARAVEL_MAIL_"+p+"_ENABLED"] = "true"
	}
	maps.Copy(env, extra)
	return newApp(t, env)
}

type obj = map[string]any

func TestWebhookRouteAnswers503And404(t *testing.T) {
	newApp(t, nil).PostJSON("/webhooks/mail/ses", obj{}).AssertStatus(503).AssertJSON(obj{"message": "Tracking disabled"})
	on := newApp(t, map[string]string{"LARAVEL_MAIL_TRACKING_ENABLED": "true"})
	on.PostJSON("/webhooks/mail/ses", obj{}).AssertNotFound().AssertJSON(obj{"message": "Provider not enabled"})
	on.PostJSON("/webhooks/mail/acme", obj{}).AssertNotFound()
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestProcessesSESNotifications(t *testing.T) {
	client := trackingApp(t, nil)
	ctx := client.Context()
	l := mailLog(t, ctx, "ses-1")
	notification := func(message obj, id string) obj {
		return obj{"Type": "Notification", "MessageId": id, "Message": jsonText(message)}
	}
	client.PostJSON("/webhooks/mail/ses", notification(obj{"notificationType": "Delivery",
		"mail": obj{"messageId": "ses-1", "timestamp": "2026-01-01T10:00:00.000Z"}, "delivery": obj{"recipients": []string{"user@example.com"}}}, "n1")).
		AssertOK().AssertJSON(obj{"message": "OK"})
	client.PostJSON("/webhooks/mail/ses", notification(obj{"notificationType": "Bounce", "mail": obj{"messageId": "ses-1"},
		"bounce": obj{"bounceType": "Permanent", "bounceSubType": "General", "bouncedRecipients": []obj{{"emailAddress": "user@example.com"}}}}, "n2")).AssertOK()
	client.PostJSON("/webhooks/mail/ses", notification(obj{"eventType": "Complaint", "mail": obj{"messageId": "ses-1"},
		"complaint": obj{"complainedRecipients": []obj{{"emailAddress": "user@example.com"}}}}, "n3")).AssertOK()
	// Unknown message ids are ignored, payloads without Type rejected.
	client.PostJSON("/webhooks/mail/ses", notification(obj{"notificationType": "Delivery", "mail": obj{"messageId": "nope"}}, "n4")).AssertOK()
	client.PostJSON("/webhooks/mail/ses", obj{"foo": "bar"}).AssertForbidden()

	e := events(t, ctx, l)
	if len(e) != 3 || e[0].Type != laravelmail.EventDelivered || *e[0].Recipient != "user@example.com" || *e[0].ProviderEventID != "n1" {
		t.Fatalf("events = %+v", e)
	}
	if !e[0].OccurredAt.Equal(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("occurred at = %v", e[0].OccurredAt)
	}
	if *e[1].BounceType != "Permanent/General" || e[2].Type != laravelmail.EventComplained {
		t.Errorf("events = %+v", e)
	}
	if s := fresh(t, ctx, l).Status; s != laravelmail.StatusComplained {
		t.Errorf("status = %s", s)
	}
}

func TestSESSubscriptionConfirmationIsAccepted(t *testing.T) {
	client := trackingApp(t, nil)
	http := httpclienttest.New(client)
	client.PostJSON("/webhooks/mail/ses", obj{"Type": "SubscriptionConfirmation", "SubscribeURL": "https://sns.test/confirm"}).AssertOK()
	http.AssertSentCount(1)
}

func signedSNS(t *testing.T, payload obj) obj {
	t.Helper()
	der := must[[]byte](t)(os.ReadFile("testdata/sns-key.der"))
	key := must[any](t)(x509.ParsePKCS8PrivateKey(der)).(*rsa.PrivateKey)
	canonical, ok := laravelmail.CanonicalMessage(payload)
	if !ok {
		t.Fatal("no canonical message")
	}
	sum := sha256.Sum256([]byte(canonical))
	sig := must[[]byte](t)(rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:]))
	out := maps.Clone(payload)
	out["Signature"] = base64.StdEncoding.EncodeToString(sig)
	return out
}

func TestVerifiesSNSSignaturesWhenEnabled(t *testing.T) {
	client := trackingApp(t, map[string]string{"LARAVEL_MAIL_SES_VERIFY_SIGNATURE": "true"})
	ctx := client.Context()
	cert := must[[]byte](t)(os.ReadFile("testdata/sns-cert.pem"))
	http := httpclienttest.New(client).Respond("https://sns.us-east-1.amazonaws.com/*", httpclienttest.Text(string(cert)))
	cfg := laravelmail.From(ctx).Config()
	valid := func(payload obj) bool { return laravelmail.ValidateWebhook(ctx, cfg, "ses", nil, nil, payload) }
	base := obj{
		"Type": "Notification", "MessageId": "n1", "TopicArn": "arn:aws:sns:us-east-1:1:mail", "Message": "{}",
		"Timestamp": "2026-01-01T00:00:00.000Z", "SignatureVersion": "2",
		"SigningCertURL": "https://sns.us-east-1.amazonaws.com/SimpleNotificationService.pem",
	}
	signed := signedSNS(t, base)
	if !valid(signed) {
		t.Error("valid signature rejected")
	}
	tampered := maps.Clone(signed)
	tampered["Message"] = `{"x":1}`
	if valid(tampered) || valid(base) {
		t.Error("tampered or unsigned accepted")
	}
	evil := maps.Clone(base)
	evil["SigningCertURL"] = "https://evil.test/cert.pem"
	if valid(signedSNS(t, evil)) {
		t.Error("foreign certificate accepted")
	}
	http.AssertSentCount(2)
	for u, want := range map[string]bool{
		"https://sns.eu-west-1.amazonaws.com/x.pem":           true,
		"https://sns.cn-north-1.amazonaws.com.cn/x.pem":       true,
		"http://sns.us-east-1.amazonaws.com/x.pem":            false,
		"https://sns.us-east-1.amazonaws.com.evil.test/x.pem": false,
	} {
		if laravelmail.IsValidCertURL(u) != want {
			t.Errorf("%s: want %v", u, want)
		}
	}
}

func TestProcessesSendGridEventsInBatches(t *testing.T) {
	client := trackingApp(t, nil)
	ctx := client.Context()
	l := mailLog(t, ctx, "sg-1")
	client.PostJSON("/webhooks/mail/sendgrid", []obj{
		{"event": "delivered", "sg_message_id": "sg-1.filter0001", "sg_event_id": "a", "email": "user@example.com", "timestamp": 1767225600},
		{"event": "bounce", "sg_message_id": "sg-1.filter0001", "sg_event_id": "b", "type": "bounce"},
		{"event": "open", "sg_message_id": "sg-1.f", "sg_event_id": "c"},
		{"event": "click", "sg_message_id": "sg-1.f", "sg_event_id": "d", "url": "https://acme.test"},
		{"event": "processed", "sg_message_id": "sg-1.f", "sg_event_id": "e"},
	}).AssertOK()
	client.PostJSON("/webhooks/mail/sendgrid", obj{"event": "deferred", "sg_message_id": "sg-1.f", "sg_event_id": "f"}).AssertOK()
	e := events(t, ctx, l)
	if len(e) != 5 {
		t.Fatalf("events = %d", len(e))
	}
	byType := map[laravelmail.EventType]laravelmail.MailTrackingEvent{}
	for _, x := range e {
		byType[x.Type] = x
	}
	if byType[laravelmail.EventDelivered].OccurredAt.Unix() != 1767225600 || *byType[laravelmail.EventClicked].URL != "https://acme.test" {
		t.Errorf("events = %+v", byType)
	}
	if _, ok := byType[laravelmail.EventDeferred]; !ok {
		t.Error("no deferral")
	}
	if s := fresh(t, ctx, l).Status; s != laravelmail.StatusBounced {
		t.Errorf("status = %s", s)
	}
}

func TestVerifiesSendGridECDSASignatures(t *testing.T) {
	key := must[*ecdsa.PrivateKey](t)(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	spki := must[[]byte](t)(x509.MarshalPKIXPublicKey(&key.PublicKey))
	client := trackingApp(t, map[string]string{"LARAVEL_MAIL_SENDGRID_VERIFICATION_KEY": base64.StdEncoding.EncodeToString(spki)})
	ctx := client.Context()
	l := mailLog(t, ctx, "sg-1")
	body := []byte(`[{"event":"delivered","sg_message_id":"sg-1.x","sg_event_id":"a"}]`)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	sum := sha256.Sum256(append([]byte(timestamp), body...))
	sig := base64.StdEncoding.EncodeToString(must[[]byte](t)(ecdsa.SignASN1(rand.Reader, key, sum[:])))

	client.PostBody("/webhooks/mail/sendgrid", "application/json", body).AssertForbidden()
	client.WithHeader("X-Twilio-Email-Event-Webhook-Signature", base64.StdEncoding.EncodeToString([]byte("forged"))).
		WithHeader("X-Twilio-Email-Event-Webhook-Timestamp", timestamp).
		PostBody("/webhooks/mail/sendgrid", "application/json", body).AssertForbidden()
	client.WithHeader("X-Twilio-Email-Event-Webhook-Signature", sig).
		WithHeader("X-Twilio-Email-Event-Webhook-Timestamp", timestamp).
		PostBody("/webhooks/mail/sendgrid", "application/json", body).AssertOK()
	if n := len(events(t, ctx, l)); n != 1 {
		t.Errorf("events = %d", n)
	}
}

func TestProcessesPostmarkEvents(t *testing.T) {
	client := trackingApp(t, nil)
	ctx := client.Context()
	l := mailLog(t, ctx, "pm-1")
	for _, payload := range []obj{
		{"RecordType": "Delivery", "MessageID": "pm-1", "Recipient": "user@example.com", "DeliveredAt": "2026-01-01T10:00:00Z"},
		{"RecordType": "Bounce", "MessageID": "pm-1", "Email": "user@example.com", "Type": "HardBounce", "TypeCode": 1, "BouncedAt": "2026-01-01T10:01:00Z"},
		{"RecordType": "Open", "MessageID": "pm-1", "ReceivedAt": "2026-01-01T10:02:00Z"},
		{"RecordType": "Click", "MessageID": "pm-1", "OriginalLink": "https://acme.test", "ReceivedAt": "2026-01-01T10:03:00Z"},
		{"RecordType": "SpamComplaint", "MessageID": "pm-1", "Email": "user@example.com"},
	} {
		client.PostJSON("/webhooks/mail/postmark", payload).AssertOK()
	}
	e := events(t, ctx, l)
	if len(e) != 5 {
		t.Fatalf("events = %d", len(e))
	}
	b, c := ofType(e, laravelmail.EventBounced), ofType(e, laravelmail.EventClicked)
	if *b.BounceType != "HardBounce/1" || *b.ProviderEventID != "pm-1-Bounce" || *b.Recipient != "user@example.com" || *c.URL != "https://acme.test" {
		t.Errorf("bounce = %+v, click = %+v", b, c)
	}
	if s := fresh(t, ctx, l).Status; s != laravelmail.StatusComplained {
		t.Errorf("status = %s", s)
	}
}

func TestChecksPostmarkBasicAuthWhenConfigured(t *testing.T) {
	client := trackingApp(t, map[string]string{"LARAVEL_MAIL_POSTMARK_WEBHOOK_USERNAME": "hook", "LARAVEL_MAIL_POSTMARK_WEBHOOK_PASSWORD": "s3cret"})
	payload := obj{"RecordType": "Delivery", "MessageID": "x"}
	basic := func(s string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(s)) }
	client.PostJSON("/webhooks/mail/postmark", payload).AssertForbidden()
	client.WithHeader("Authorization", basic("hook:wrong")).PostJSON("/webhooks/mail/postmark", payload).AssertForbidden()
	client.WithHeader("Authorization", basic("hook:s3cret")).PostJSON("/webhooks/mail/postmark", payload).AssertOK()
}

func TestProcessesMailgunEvents(t *testing.T) {
	client := trackingApp(t, nil)
	ctx := client.Context()
	l := mailLog(t, ctx, "<mg-1@acme.test>")
	headers := obj{"headers": obj{"message-id": "mg-1@acme.test"}}
	for _, data := range []obj{
		{"id": "a", "event": "delivered", "timestamp": 1767225600.5, "recipient": "user@example.com", "message": headers},
		{"id": "b", "event": "failed", "severity": "permanent", "reason": "bounce", "recipient": "user@example.com", "message": headers},
		{"id": "c", "event": "opened", "message": headers},
		{"id": "d", "event": "clicked", "url": "https://acme.test", "message": headers},
		{"id": "e", "event": "complained", "message": headers},
	} {
		client.PostJSON("/webhooks/mail/mailgun", obj{"event-data": data}).AssertOK()
	}
	e := events(t, ctx, l)
	if len(e) != 5 {
		t.Fatalf("events = %d", len(e))
	}
	if *e[1].BounceType != "permanent/bounce" || e[0].OccurredAt.UnixMilli() != 1767225600500 {
		t.Errorf("events = %+v", e)
	}
	if s := fresh(t, ctx, l).Status; s != laravelmail.StatusComplained {
		t.Errorf("status = %s", s)
	}
}

func TestVerifiesMailgunSignaturesWhenConfigured(t *testing.T) {
	client := trackingApp(t, map[string]string{"LARAVEL_MAIL_MAILGUN_SIGNING_KEY": "mg-key"})
	ctx := client.Context()
	l := mailLog(t, ctx, "mg-1")
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	h := hmac.New(sha256.New, []byte("mg-key"))
	h.Write([]byte(timestamp + "tok"))
	data := obj{"id": "a", "event": "delivered", "message": obj{"headers": obj{"message-id": "mg-1"}}}
	client.PostJSON("/webhooks/mail/mailgun", obj{"signature": obj{"timestamp": timestamp, "token": "tok", "signature": "00"}, "event-data": data}).
		AssertForbidden().AssertJSON(obj{"message": "Invalid signature"})
	client.PostJSON("/webhooks/mail/mailgun", obj{"signature": obj{"timestamp": timestamp, "token": "tok", "signature": hex.EncodeToString(h.Sum(nil))}, "event-data": data}).
		AssertOK()
	if n := len(events(t, ctx, l)); n != 1 {
		t.Errorf("events = %d", n)
	}
}

func TestProcessesResendEvents(t *testing.T) {
	client := trackingApp(t, nil)
	ctx := client.Context()
	l := mailLog(t, ctx, "rs-1")
	for n, e := range []struct {
		kind  string
		extra obj
	}{
		{"email.delivered", obj{"to": []string{"user@example.com"}}},
		{"email.bounced", obj{"to": []string{"user@example.com"}, "bounce_type": "hard"}},
		{"email.opened", obj{}},
		{"email.clicked", obj{"click": obj{"link": "https://acme.test"}}},
		{"email.delivery_delayed", obj{}},
		{"email.complained", obj{"to": []string{"user@example.com"}}},
		{"email.sent", obj{}},
	} {
		data := obj{"email_id": "rs-1", "created_at": "2026-01-01T10:00:00.000Z"}
		maps.Copy(data, e.extra)
		client.WithHeader("Svix-Id", fmt.Sprintf("msg_%d", n+1)).PostJSON("/webhooks/mail/resend", obj{"type": e.kind, "data": data}).AssertOK()
	}
	client.PostJSON("/webhooks/mail/resend", obj{"type": "email.delivered", "data": obj{"email_id": "unknown"}}).AssertOK()
	e := events(t, ctx, l)
	if len(e) != 6 {
		t.Fatalf("events = %d", len(e))
	}
	if *e[1].BounceType != "hard" || *e[1].ProviderEventID != "msg_2" || e[4].Type != laravelmail.EventDeferred {
		t.Errorf("events = %+v", e)
	}
	if s := fresh(t, ctx, l).Status; s != laravelmail.StatusComplained {
		t.Errorf("status = %s", s)
	}
}

func TestVerifiesResendSvixSignaturesWhenConfigured(t *testing.T) {
	secret := []byte("resend-secret-key")
	client := trackingApp(t, map[string]string{"LARAVEL_MAIL_RESEND_SIGNING_SECRET": "whsec_" + base64.StdEncoding.EncodeToString(secret)})
	ctx := client.Context()
	l := mailLog(t, ctx, "rs-1")
	body := []byte(`{"type":"email.delivered","data":{"email_id":"rs-1"}}`)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	h := hmac.New(sha256.New, secret)
	h.Write([]byte("msg_1." + timestamp + "." + string(body)))
	client.PostBody("/webhooks/mail/resend", "application/json", body).AssertForbidden()
	client.WithHeader("Svix-Id", "msg_1").WithHeader("Svix-Timestamp", timestamp).
		WithHeader("Svix-Signature", "v1,"+base64.StdEncoding.EncodeToString(h.Sum(nil))).
		PostBody("/webhooks/mail/resend", "application/json", body).AssertOK()
	if n := len(events(t, ctx, l)); n != 1 {
		t.Errorf("events = %d", n)
	}
}

func TestWebhooksAreIdempotentPerProviderEventID(t *testing.T) {
	client := trackingApp(t, nil)
	ctx := client.Context()
	l := mailLog(t, ctx, "sg-1")
	delivered := obj{"event": "delivered", "sg_message_id": "sg-1", "sg_event_id": "same"}
	client.PostJSON("/webhooks/mail/sendgrid", delivered).AssertOK()
	client.PostJSON("/webhooks/mail/sendgrid", delivered).AssertOK()
	client.PostJSON("/webhooks/mail/sendgrid", obj{"event": "open", "sg_message_id": "sg-1", "sg_event_id": "other"}).AssertOK()
	if n := len(events(t, ctx, l)); n != 2 {
		t.Errorf("events = %d", n)
	}
}

func TestWebhooksDispatchTheTrackingEvents(t *testing.T) {
	client := trackingApp(t, nil)
	fake := eventtest.New(client, eventtest.Only(laravelmail.MailDelivered{}))
	mailLog(t, client.Context(), "sg-1")
	client.PostJSON("/webhooks/mail/sendgrid", obj{"event": "delivered", "sg_message_id": "sg-1", "sg_event_id": "a"}).AssertOK()
	fake.AssertDispatched(func(e laravelmail.MailDelivered) bool { return *e.MailLog.ProviderMessageID == "sg-1" })
}

func TestBounceWebhookSuppressesTheRecipient(t *testing.T) {
	client := trackingApp(t, map[string]string{"LARAVEL_MAIL_SUPPRESSION_ENABLED": "true"})
	ctx := client.Context()
	mailLog(t, ctx, "pm-1")
	// HardBounce/1 doesn't read as permanent (PHP checks Permanent*/permanent*/hard).
	client.PostJSON("/webhooks/mail/postmark", obj{"RecordType": "Bounce", "MessageID": "pm-1", "Email": "user@example.com", "Type": "HardBounce", "TypeCode": 1}).AssertOK()
	client.PostJSON("/webhooks/mail/mailgun", obj{"event-data": obj{"id": "x", "event": "failed", "severity": "permanent",
		"recipient": "user@example.com", "message": obj{"headers": obj{"message-id": "pm-1"}}}}).AssertOK()
	if row := suppression(t, ctx, "user@example.com"); row.Reason != laravelmail.ReasonHardBounce || *row.Provider != "mailgun" {
		t.Errorf("row = %+v", row)
	}
}

// ---- Templates ----

func TestRendersPlaceholders(t *testing.T) {
	data := obj{"name": "<Ann>", "user": obj{"city": "Rio"}, "n": 3}
	for template, want := range map[string]string{
		"Hi {{ $name }}!":                         "Hi &lt;Ann&gt;!",
		"Hi {!! $name !!}":                        "Hi <Ann>",
		"{{ user.city }} {{$n}} [{{ $missing }}]": "Rio 3 []",
	} {
		if got := laravelmail.RenderString(template, data); got != want {
			t.Errorf("%s = %q, want %q", template, got, want)
		}
	}
}

func TestVersionsTemplatesOnCreateAndContentChanges(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	tpl := welcome(t, ctx, "welcome")
	versions := must[[]laravelmail.MailTemplateVersion](t)(tpl.Versions(ctx))
	if len(versions) != 1 || versions[0].VersionNumber != 1 || *versions[0].ChangeNote != "Initial version" || versions[0].TextBody.Get("en") != "Hello {{ $name }}" {
		t.Fatalf("versions = %+v", versions)
	}
	check(t, model.Update(ctx, &tpl, db.Values{"name": "Renamed"}))
	if n := len(must[[]laravelmail.MailTemplateVersion](t)(tpl.Versions(ctx))); n != 1 {
		t.Errorf("a rename made a version: %d", n)
	}
	check(t, model.Update(ctx, &tpl, db.Values{"subject": laravelmail.Translations{"en": "New subject"}}))
	check(t, model.Update(ctx, &tpl, db.Values{"html_body": laravelmail.Translations{"en": "<p>New</p>"}}))
	versions = must[[]laravelmail.MailTemplateVersion](t)(tpl.Versions(ctx))
	var numbers []int64
	for _, v := range versions {
		numbers = append(numbers, v.VersionNumber)
	}
	if !slices.Equal(numbers, []int64{1, 2, 3}) || versions[2].HTMLBody.Get("en") != "<p>New</p>" {
		t.Errorf("versions = %v", numbers)
	}
}

func TestTemplateContentFallsBackBetweenLocales(t *testing.T) {
	client := newApp(t, map[string]string{"APP_LOCALE": "pt_BR"})
	ctx := client.Context()
	tpl := welcome(t, ctx, "welcome")
	if tpl.SubjectFor(ctx, "") != "Bem-vindo {{ $name }}" || tpl.SubjectFor(ctx, "en") != "Welcome {{ $name }}" ||
		tpl.HTMLBodyFor(ctx, "fr") != "<p>Hello {{ $name }}</p>" || tpl.TextBodyFor(ctx, "") != "Hello {{ $name }}" {
		t.Error("locale fallback")
	}
}

func TestPreviewsTemplatesWithExamplesLayoutAndLocale(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_INLINE_CSS": "false"})
	ctx := client.Context()
	tpl := welcome(t, ctx, "welcome")
	if p := must[laravelmail.Preview](t)(tpl.Preview(ctx, nil, "")); p != (laravelmail.Preview{Subject: "Welcome World", HTML: "<p>Hello World</p>", Text: "Hello World"}) {
		t.Errorf("preview = %+v", p)
	}
	if p := must[laravelmail.Preview](t)(tpl.Preview(ctx, obj{"name": "Ann"}, "pt_BR")); p.Subject != "Bem-vindo Ann" || p.HTML != "<p>Olá Ann</p>" {
		t.Errorf("preview = %+v", p)
	}
	check(t, model.Update(ctx, &tpl, db.Values{"layout": "<main>{!! $slot !!}</main>", "text_body": nil}))
	if p := must[laravelmail.Preview](t)(tpl.Preview(ctx, nil, "")); p.HTML != "<main><p>Hello World</p></main>" || p.Text != "" {
		t.Errorf("preview = %+v", p)
	}
}

func TestInlinesCSSUnlessDisabled(t *testing.T) {
	html := func(env map[string]string) string {
		client := newApp(t, env)
		ctx := client.Context()
		tpl := welcome(t, ctx, "styled")
		check(t, model.Update(ctx, &tpl, db.Values{"html_body": laravelmail.Translations{"en": "<html><head><style>p { color: red; }</style></head><body><p>Hi</p></body></html>"}}))
		return must[laravelmail.Preview](t)(tpl.Preview(ctx, nil, "")).HTML
	}
	if inlined := html(nil); !strings.Contains(inlined, `<p style="color:red">Hi</p>`) {
		t.Errorf("inlined = %s", inlined)
	}
	if raw := html(map[string]string{"LARAVEL_MAIL_INLINE_CSS": "false"}); !strings.Contains(raw, "<p>Hi</p>") || !strings.Contains(raw, "<style>") {
		t.Errorf("raw = %s", raw)
	}
}

func TestTemplateMailRendersSendsAndLinksTheLog(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_INLINE_CSS": "false"})
	ctx, mails := client.Context(), mailtest.New(client)
	tpl := welcome(t, ctx, "welcome")
	m := must[laravelmail.TemplateMail](t)(laravelmail.LoadTemplateMail(ctx, "welcome", obj{"name": "Ann"}))
	if m.Template == nil || m.Template.ID != tpl.ID {
		t.Fatal("template not loaded")
	}
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("ann@example.com")).Send(ctx, m))
	mails.AssertSent(func(m laravelmail.TemplateMail, email *mail.Email) bool {
		return m.Key == "welcome" && email.Subject == "Welcome Ann" && email.HTML == "<p>Hello Ann</p>" && email.Text == "Hello Ann"
	})
	l := fresh(t, ctx, *d.Log)
	if *l.MailTemplateID != tpl.ID || must[*laravelmail.MailTemplate](t)(l.Template(ctx)).Key != "welcome" {
		t.Errorf("template id = %v", l.MailTemplateID)
	}
	plain := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("ann@example.com")).Send(ctx, mail.Message{Text: "x"}))
	if fresh(t, ctx, *plain.Log).MailTemplateID != nil {
		t.Error("plain email linked to a template")
	}
}

func TestTemplateMailRespectsLocaleActivityAndSwitch(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_INLINE_CSS": "false"})
	ctx := client.Context()
	tpl := welcome(t, ctx, "welcome")
	m := must[laravelmail.TemplateMail](t)(laravelmail.LoadTemplateMail(ctx, "welcome", obj{"name": "Ann"}))
	if m.WithLocale("pt_BR").Build(ctx).Subject != "Bem-vindo Ann" {
		t.Error("locale")
	}
	check(t, model.Update(ctx, &tpl, db.Values{"is_active": false}))
	inactive := must[laravelmail.TemplateMail](t)(laravelmail.LoadTemplateMail(ctx, "welcome", nil))
	if inactive.Template != nil || inactive.Build(ctx).Subject != "" {
		t.Error("inactive template used")
	}
	injected := laravelmail.NewTemplateMail(ctx, "whatever", obj{"name": "Bo"}).UseTemplate(tpl)
	if injected.Build(ctx).Subject != "Welcome Bo" {
		t.Error("injected template")
	}

	off := newApp(t, map[string]string{"LARAVEL_MAIL_TEMPLATES_ENABLED": "false"})
	welcome(t, off.Context(), "welcome")
	if m := must[laravelmail.TemplateMail](t)(laravelmail.LoadTemplateMail(off.Context(), "welcome", nil)); m.Template != nil {
		t.Error("templates off but loaded")
	}
}

func TestAddsListUnsubscribeHeadersWhenEnabled(t *testing.T) {
	client := newApp(t, map[string]string{
		"LARAVEL_MAIL_UNSUBSCRIBE_ENABLED": "true",
		"LARAVEL_MAIL_UNSUBSCRIBE_URL":     "https://acme.test/unsubscribe?email={email}",
		"LARAVEL_MAIL_UNSUBSCRIBE_MAILTO":  "unsubscribe@acme.test",
	})
	ctx := client.Context()
	welcome(t, ctx, "welcome")
	msg := must[laravelmail.TemplateMail](t)(laravelmail.LoadTemplateMail(ctx, "welcome", nil)).To("a+b@example.com").Build(ctx)
	if got := msg.Headers["List-Unsubscribe"]; got != "<https://acme.test/unsubscribe?email=a%2Bb%40example.com>, <mailto:unsubscribe@acme.test?subject=unsubscribe>" {
		t.Errorf("List-Unsubscribe = %s", got)
	}
	if msg.Headers["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" {
		t.Errorf("headers = %v", msg.Headers)
	}

	off := newApp(t, nil)
	welcome(t, off.Context(), "welcome")
	msg = must[laravelmail.TemplateMail](t)(laravelmail.LoadTemplateMail(off.Context(), "welcome", nil)).To("a@example.com").Build(ctx)
	if _, ok := msg.Headers["List-Unsubscribe"]; ok {
		t.Error("unsubscribe off but sent")
	}
}

func TestSendTemplateIsTheTemplateChannel(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_INLINE_CSS": "false"})
	ctx, mails := client.Context(), mailtest.New(client)
	welcome(t, ctx, "welcome")
	must[laravelmail.Delivery](t)(laravelmail.SendTemplate(ctx, "welcome", "ann@example.com", obj{"name": "Ann"}, "pt_BR"))
	mails.AssertSent(func(_ laravelmail.TemplateMail, email *mail.Email) bool {
		return email.HasTo("ann@example.com") && email.Subject == "Bem-vindo Ann"
	})
}

// ---- Previews ----

func TestPreviewRoutesRenderLogsAndTemplates(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_PREVIEW_ENABLED": "true", "LARAVEL_MAIL_INLINE_CSS": "false"})
	ctx := client.Context()
	l := mailLog(t, ctx, "m-1")
	empty := laravelmail.MailLog{Subject: str("x")}
	check(t, model.Create(ctx, &empty))
	tpl := welcome(t, ctx, "welcome")
	logURL := local(must[string](t)(l.PreviewURL(ctx)))
	templateURL := local(must[string](t)(tpl.PreviewURL(ctx)))
	client.Get(logURL).AssertOK().AssertSee("<p>Hello</p>")
	client.Get(local(must[string](t)(empty.PreviewURL(ctx)))).AssertOK().AssertSee("No HTML body available.")
	client.Get(templateURL).AssertOK().AssertSee("<p>Hello World</p>")
	client.Get(templateURL + "&locale=pt_BR").AssertForbidden()
	client.Get(local(client.SignedRoute("laravel-mail.preview.mail-log", "id", uuid.NewV7().String()))).AssertNotFound()
	client.Get(logURL + "x").AssertForbidden()
	client.Get(strings.Split(logURL, "?")[0]).AssertForbidden()
}

func TestPreviewIs404WhenDisabledAndOpenWhenUnsigned(t *testing.T) {
	off := newApp(t, nil)
	l := mailLog(t, off.Context(), "m-1")
	if u := must[string](t)(l.PreviewURL(off.Context())); u != "" {
		t.Errorf("url = %s", u)
	}
	off.Get("/mail/preview/mail-log/" + l.ID.String()).AssertNotFound()

	open := newApp(t, map[string]string{"LARAVEL_MAIL_PREVIEW_ENABLED": "true", "LARAVEL_MAIL_PREVIEW_SIGNED_URLS": "false"})
	l = mailLog(t, open.Context(), "m-1")
	open.Get("/mail/preview/mail-log/" + l.ID.String()).AssertOK().AssertSee("<p>Hello</p>")
	open.Get("/mail/preview/mail-log/not-a-uuid").AssertNotFound()
}

// ---- Resend and retry ----

func TestResendsALoggedEmail(t *testing.T) {
	client := newApp(t, nil)
	ctx, mails := client.Context(), mailtest.New(client)
	l := laravelmail.MailLog{
		Mailer: str("log"), Subject: str("Again"), From: addresses("shop@example.com"), To: addresses("a@example.com"),
		CC: addresses("c@example.com"), BCC: addresses("b@example.com"), HTMLBody: str("<p>Again</p>"), TextBody: str("Again"),
		Status: laravelmail.StatusFailed,
	}
	check(t, model.Create(ctx, &l))
	if d := must[laravelmail.Delivery](t)(laravelmail.Resend(ctx, &l)); !d.Sent() {
		t.Fatal("not sent")
	}
	mails.AssertSent(func(_ mail.Message, e *mail.Email) bool {
		return e.HasTo("a@example.com") && e.HasCC("c@example.com") && e.HasBCC("b@example.com") &&
			e.Subject == "Again" && e.HTML == "<p>Again</p>" && e.From.Email == "shop@example.com"
	})
}

func failedLog(t *testing.T, ctx context.Context) laravelmail.MailLog {
	t.Helper()
	l := laravelmail.MailLog{Subject: str("Oops"), To: addresses("a@example.com"), TextBody: str("x"), Status: laravelmail.StatusFailed}
	check(t, model.Create(ctx, &l))
	return l
}

func TestRetriesFailedEmailsUpToTheLimit(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_RETRY_ENABLED": "true", "LARAVEL_MAIL_RETRY_MAX_ATTEMPTS": "2"})
	ctx, mails := client.Context(), mailtest.New(client)
	l := failedLog(t, ctx)
	if !must[bool](t)(laravelmail.Retry(ctx, &l)) || l.Status != laravelmail.StatusPending || l.Meta("retry_count") != float64(1) || l.Meta("last_retry_at") == nil {
		t.Fatalf("log = %+v, metadata = %v", l, l.Metadata)
	}
	if !must[bool](t)(laravelmail.Retry(ctx, &l)) || must[bool](t)(laravelmail.Retry(ctx, &l)) {
		t.Error("limit")
	}
	mails.AssertSentTimes[mail.Message](2)

	off := newApp(t, nil)
	l = failedLog(t, off.Context())
	if must[bool](t)(laravelmail.Retry(off.Context(), &l)) {
		t.Error("retried while disabled")
	}
}

func TestRetryCommandSkipsHardBounces(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_RETRY_ENABLED": "true"})
	ctx := client.Context()
	failedLog(t, ctx)
	for _, kind := range []string{"Permanent/General", "Transient/General"} {
		l := laravelmail.MailLog{To: addresses("x@example.com"), TextBody: str("x"), Status: laravelmail.StatusBounced}
		check(t, model.Create(ctx, &l))
		record(t, ctx, &l, laravelmail.EventBounced, laravelmail.ProviderSES, laravelmail.EventDetails{BounceType: kind})
	}
	client.Command("mail:retry").AssertSuccessful().AssertErrorOutputContains("Retried 1 email(s), skipped 0.")
	client.Command("mail:retry --status=bounced").AssertSuccessful().AssertErrorOutputContains("Retried 1 email(s), skipped 1.")
	client.Command("mail:retry --status=bounced --hours=-1").AssertErrorOutputContains("No emails to retry.")
	newApp(t, nil).Command("mail:retry").AssertSuccessful().AssertErrorOutputContains("Mail retry is disabled.")
}

// ---- Prune ----

func oldLog(t *testing.T, ctx context.Context, status laravelmail.MailStatus, days int) {
	t.Helper()
	at := time.Now().AddDate(0, 0, -days)
	check(t, model.Create(ctx, &laravelmail.MailLog{Subject: str("old"), Status: status, CreatedAt: at, UpdatedAt: at}))
}

func TestPrunesOldLogs(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	oldLog(t, ctx, laravelmail.StatusSent, 40)
	oldLog(t, ctx, laravelmail.StatusSent, 10)
	client.Command("mail:prune").AssertSuccessful().AssertErrorOutputContains("Pruned 1 mail log(s) older than 30 days.")
	client.Command("mail:prune").AssertErrorOutputContains("No mail logs to prune.")
	client.Command("mail:prune --days=5").AssertErrorOutputContains("Pruned 1 mail log(s) older than 5 days.")
	newApp(t, map[string]string{"LARAVEL_MAIL_PRUNE_ENABLED": "false"}).Command("mail:prune").
		AssertErrorOutputContains("Mail log pruning is disabled.")
}

func TestPrunesPerStatusPolicy(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_PRUNE_POLICIES": "delivered:10,bounced:60"})
	ctx := client.Context()
	oldLog(t, ctx, laravelmail.StatusDelivered, 20)
	oldLog(t, ctx, laravelmail.StatusBounced, 20)
	oldLog(t, ctx, laravelmail.StatusBounced, 70)
	oldLog(t, ctx, laravelmail.StatusSent, 400)
	client.Command("mail:prune").
		AssertErrorOutputContains("Pruned 1 'bounced' mail log(s) older than 60 days.").
		AssertErrorOutputContains("Pruned 1 'delivered' mail log(s) older than 10 days.")
	if n := count[laravelmail.MailLog](t, ctx); n != 2 {
		t.Errorf("logs = %d", n)
	}
}

func TestPruneDeletesStoredAttachments(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_STORE_ATTACHMENT_FILES": "true"})
	ctx := client.Context()
	mailtest.New(client)
	msg := mail.Message{Text: "x", Attachments: []mail.Attachment{mail.AttachData([]byte("hello"), "a.txt")}}
	d := must[laravelmail.Delivery](t)(laravelmail.To(mail.Addr("a@example.com")).Send(ctx, msg))
	path := d.Log.Attachments.V[0].Path
	client.Disk("local").AssertExists(path)
	client.Command("mail:prune --days=-1").AssertSuccessful()
	client.Disk("local").AssertMissing(path)
}

// ---- Commands ----

func TestSendTestCommandSendsWithExampleAndCustomData(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_INLINE_CSS": "false"})
	ctx := client.Context()
	mailtest.New(client)
	welcome(t, ctx, "welcome")
	inactive := welcome(t, ctx, "inactive")
	check(t, model.Update(ctx, &inactive, db.Values{"is_active": false}))
	client.Command("mail:send-test welcome ann@example.com").AssertSuccessful().
		AssertErrorOutputContains("Test email sent to ann@example.com using template 'welcome'.")
	client.CommandArgs([]string{"mail:send-test", "--data", `{"name":"Bo"}`, "--locale=pt_BR", "welcome", "bo@example.com"}).AssertSuccessful()
	client.Command("mail:send-test missing ann@example.com").AssertFailed()
	client.Command("mail:send-test inactive ann@example.com").AssertFailed().
		AssertErrorOutputContains("Template with key 'inactive' not found or inactive.")
	subjects := must[[]string](t)(model.Query[laravelmail.MailLog]().OrderBy("created_at").Pluck[string](ctx, "subject"))
	if !slices.Equal(subjects, []string{"Welcome World", "Bem-vindo Bo"}) {
		t.Errorf("subjects = %v", subjects)
	}
}

func TestTemplatesCommandListsTemplates(t *testing.T) {
	client := newApp(t, nil)
	client.Command("mail:templates").AssertSuccessful().AssertErrorOutputContains("No templates found.")
	welcome(t, client.Context(), "welcome")
	client.Command("mail:templates").AssertSuccessful().
		AssertOutputContains("welcome").AssertOutputContains("en, pt_BR").AssertOutputContains("Yes")
}

// ---- Stats and campaigns ----

func tracked(t *testing.T, ctx context.Context, status laravelmail.MailStatus, tags []string, opened bool, clicked string) {
	t.Helper()
	l := laravelmail.MailLog{Subject: str("c"), Status: status}
	if len(tags) > 0 {
		l.Tags = &db.JSON[[]string]{V: tags}
	}
	check(t, model.Create(ctx, &l))
	if opened {
		record(t, ctx, &l, laravelmail.EventOpened, laravelmail.ProviderPixel, laravelmail.EventDetails{})
	}
	if clicked != "" {
		now := time.Now()
		record(t, ctx, &l, laravelmail.EventClicked, laravelmail.ProviderPixel, laravelmail.EventDetails{URL: clicked, OccurredAt: &now})
	}
}

func TestComputesMailStats(t *testing.T) {
	client := newApp(t, nil)
	ctx := client.Context()
	if r := must[float64](t)(laravelmail.LastDays(7).DeliveryRate(ctx)); r != 0 {
		t.Errorf("empty rate = %v", r)
	}
	tracked(t, ctx, laravelmail.StatusDelivered, nil, true, "")
	tracked(t, ctx, laravelmail.StatusDelivered, nil, true, "https://a.test")
	tracked(t, ctx, laravelmail.StatusBounced, nil, false, "")
	tracked(t, ctx, laravelmail.StatusPending, nil, false, "")
	s := laravelmail.LastDays(7)
	got := []int64{}
	for _, f := range []func(context.Context) (int64, error){s.Sent, s.Delivered, s.Bounced, s.Opened, s.Clicked} {
		got = append(got, must[int64](t)(f(ctx)))
	}
	if !slices.Equal(got, []int64{3, 2, 1, 2, 1}) {
		t.Errorf("counts = %v", got)
	}
	if r := must[float64](t)(s.DeliveryRate(ctx)); r != 66.67 {
		t.Errorf("delivery rate = %v", r)
	}
	if r := must[float64](t)(s.BounceRate(ctx)); r != 33.33 {
		t.Errorf("bounce rate = %v", r)
	}
	daily := must[[]laravelmail.DailyStats](t)(s.Daily(ctx))
	if len(daily) != 1 || daily[0].Sent != 3 || daily[0].Delivered != 2 || daily[0].Bounced != 1 {
		t.Errorf("daily = %+v", daily)
	}
}

func TestStatsCommandPrintsTheTable(t *testing.T) {
	client := newApp(t, nil)
	client.Command("mail:stats").AssertSuccessful().AssertErrorOutputContains("Mail statistics for the last 7 days:")
	tracked(t, client.Context(), laravelmail.StatusDelivered, nil, true, "")
	client.Command("mail:stats --days=30").AssertSuccessful().
		AssertErrorOutputContains("Mail statistics for the last 30 days:").AssertOutputContains("100%")
}

func TestReportsCampaignsByTag(t *testing.T) {
	client := newApp(t, map[string]string{"LARAVEL_MAIL_CAMPAIGNS_ENABLED": "true"})
	ctx := client.Context()
	tracked(t, ctx, laravelmail.StatusDelivered, []string{"spring"}, true, "https://a.test")
	tracked(t, ctx, laravelmail.StatusDelivered, []string{"spring"}, true, "https://a.test")
	tracked(t, ctx, laravelmail.StatusBounced, []string{"spring"}, false, "")
	tracked(t, ctx, laravelmail.StatusDelivered, []string{"spring", "vip"}, true, "https://b.test")
	tracked(t, ctx, laravelmail.StatusDelivered, nil, true, "")

	var report laravelmail.CampaignReport
	if tags := must[[]string](t)(report.Tags(ctx)); !slices.Equal(tags, []string{"spring", "vip"}) {
		t.Errorf("tags = %v", tags)
	}
	s := must[laravelmail.CampaignStats](t)(report.Stats(ctx, "spring"))
	if s.Sent != 4 || s.Delivered != 3 || s.Bounced != 1 || s.Opened != 3 || s.Clicked != 3 {
		t.Errorf("stats = %+v", s)
	}
	if s.DeliveryRate() != 75 || s.ClickToOpenRate() != 100 {
		t.Errorf("rates = %v %v", s.DeliveryRate(), s.ClickToOpenRate())
	}
	if s.Links[0] != (laravelmail.LinkStats{URL: "https://a.test", Clicks: 2, Unique: 2}) {
		t.Errorf("links = %+v", s.Links)
	}
	if clicks := s.ToMap()["links"].(map[string]any)["https://b.test"].(map[string]any)["clicks"]; clicks != int64(1) {
		t.Errorf("map = %v", s.ToMap())
	}
	if all := must[[]laravelmail.CampaignStats](t)(report.All(ctx)); len(all) != 2 {
		t.Errorf("all = %d", len(all))
	}
	if u := must[laravelmail.CampaignStats](t)(report.Stats(ctx, "nope")); u.Sent != 0 || u.OpenRate() != 0 {
		t.Errorf("unknown = %+v", u)
	}
	client.Command("mail:campaign").AssertSuccessful().AssertOutputContains("spring").AssertOutputContains("vip")
	client.Command("mail:campaign spring").AssertSuccessful().
		AssertErrorOutputContains(`Campaign "spring"`).AssertOutputContains("https://a.test")
}

func TestCampaignCommandWarnsWhenDisabled(t *testing.T) {
	newApp(t, nil).Command("mail:campaign").AssertSuccessful().
		AssertErrorOutputContains("Campaign tracking is off").AssertErrorOutputContains("No tagged emails in this period.")
}

func TestConfigReadsTheEnv(t *testing.T) {
	cfg := laravelmail.ConfigFromEnv(config.NewEnv(map[string]string{
		"LARAVEL_MAIL_PRUNE_POLICIES":      "delivered:30, bounced:90",
		"LARAVEL_MAIL_SUPPRESSION_ENABLED": "true",
		"LARAVEL_MAIL_PIXEL_ROUTE_PREFIX":  "t",
	}))
	if cfg.PrunePolicies["bounced"] != 90 || !cfg.SuppressionEnabled || !cfg.LoggingEnabled || cfg.TrackingEnabled {
		t.Errorf("cfg = %+v", cfg)
	}
	if cfg.PixelRoutePrefix != "t" || cfg.TrackingRoutePrefix != "webhooks/mail" {
		t.Errorf("prefixes = %s %s", cfg.PixelRoutePrefix, cfg.TrackingRoutePrefix)
	}
}

func TestSNSCanonicalMessageFollowsTheDocumentedOrder(t *testing.T) {
	got, ok := laravelmail.CanonicalMessage(obj{"Type": "Notification", "Message": "m", "MessageId": "1", "Timestamp": "t", "TopicArn": "a", "Subject": "s"})
	if !ok || got != "Message\nm\nMessageId\n1\nSubject\ns\nTimestamp\nt\nTopicArn\na\nType\nNotification\n" {
		t.Errorf("canonical = %q", got)
	}
	if _, ok := laravelmail.CanonicalMessage(obj{"Type": "Other"}); ok {
		t.Error("unknown type")
	}
}

func TestTranslationsFallBack(t *testing.T) {
	tr := laravelmail.Translations{"en": "Billing", "pt_BR": "Faturamento"}
	if tr.TranslateWith("pt_BR", "en") != "Faturamento" || tr.TranslateWith("es", "en") != "Billing" ||
		(laravelmail.Translations{"pt_BR": "x", "en": ""}).TranslateWith("es", "en") != "x" {
		t.Error("fallback")
	}
	if v, _ := tr.Value(); v != `{"en":"Billing","pt_BR":"Faturamento"}` {
		t.Errorf("value = %v", v)
	}
}
