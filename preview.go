package laravelmail

import (
	"cmp"
	"context"
	"uuid"

	"go.laravel.com/urls"
	"go.laravel.com/web"
)

func previewURL(ctx context.Context, route string, id uuid.UUID) (string, error) {
	cfg := settings(ctx)
	if !cfg.PreviewEnabled {
		return "", nil
	}
	if cfg.PreviewSignedURLs {
		return urls.SignedRoute(ctx, route, "id", id.String())
	}
	return urls.Route(ctx, route, "id", id.String())
}

func previewID(r *web.Request) (uuid.UUID, *web.Response) {
	cfg := settings(r)
	if !cfg.PreviewEnabled {
		return uuid.UUID{}, web.Abort(404)
	}
	if cfg.PreviewSignedURLs && !r.HasValidSignature() {
		return uuid.UUID{}, web.Abortf(403, "Invalid signature.")
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return id, web.Abort(404)
	}
	return id, nil
}

// ShowMailLog is GET /mail/preview/mail-log/{id}: the logged HTML body. 404 when previews are
// off or the log doesn't exist, 403 for a bad signature.
func ShowMailLog(r *web.Request) *web.Response {
	id, abort := previewID(r)
	if abort != nil {
		return abort
	}
	log, err := find[MailLog](r, id)
	if err != nil {
		return web.Fail(err)
	}
	if log == nil {
		return web.Abort(404)
	}
	return web.HTML(cmp.Or(deref(log.HTMLBody), "<p>No HTML body available.</p>"))
}

// ShowTemplate is GET /mail/preview/template/{id}?locale=: the template rendered with its
// variables' examples.
func ShowTemplate(r *web.Request) *web.Response {
	id, abort := previewID(r)
	if abort != nil {
		return abort
	}
	t, err := find[MailTemplate](r, id)
	if err != nil {
		return web.Fail(err)
	}
	if t == nil {
		return web.Abort(404)
	}
	p, err := t.Preview(r, nil, r.URL.Query().Get("locale"))
	if err != nil {
		return web.Fail(err)
	}
	return web.HTML(p.HTML)
}
