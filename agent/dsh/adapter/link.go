package adapter

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Link answers where one DSH session's page lives: the daemon's own page, with
// the session the page reads as `?session=<id>` and, when the reader is on a
// private origin, the token that page accepts.
//
// The origin comes from the caller -- it knows which origin the reader reaches
// this backend on (a public mapping, a pinned origin, this page itself) -- and
// from this source's own endpoint when the caller could not say. An empty
// origin asks for a path on the page the reader is already on, which is how an
// embedded backend is reached.
func (a *Adapter) Link(ctx context.Context, sessionID string, opts sessiondata.LinkOptions) (sessiondata.Link, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Link{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.Link{}, nil
	}
	base := strings.TrimSpace(opts.Base)
	if base == "" && opts.UseOwnOrigin {
		base = a.ownOrigin()
	}
	u := &url.URL{}
	if base != "" {
		parsed, err := url.Parse(base)
		if err != nil {
			return sessiondata.Link{}, fmt.Errorf("dsh session link origin: %w", err)
		}
		u = parsed
	}
	u.Path = "/"
	q := u.Query()
	q.Set("session", sessionID)
	// A public mapping carries its own door: the backend's token must not ride a
	// link that is seen and shared beyond this machine.
	token := ""
	if !opts.OmitCredential {
		token = strings.TrimSpace(a.src.Endpoint.Token)
	}
	if token != "" {
		q.Set("token", token)
	} else {
		q.Del("token")
	}
	u.RawQuery = q.Encode()
	return sessiondata.Link{URL: u.String()}, nil
}

// ownOrigin is the origin this source's daemon answers on, when the caller had
// no origin to build the link on: the configured endpoint first, then the
// daemon's own record in this source's home, then the default port.
func (a *Adapter) ownOrigin() string {
	if origin := strings.TrimSpace(a.src.Endpoint.Origin); origin != "" {
		return origin
	}
	client, err := a.webClient()
	if err == nil {
		if rec, derr := client.Discover(); derr == nil && strings.TrimSpace(rec.Origin) != "" {
			return strings.TrimSpace(rec.Origin)
		}
	}
	return web.OriginForPort(0)
}
