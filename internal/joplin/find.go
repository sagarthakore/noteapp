package joplin

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

var (
	// errNotJoplin: something answered, but not a Joplin Server.
	errNotJoplin = errors.New("this doesn't look like a Joplin Server")
	// errOrigin: a Joplin Server that expects to be called by another name.
	errOrigin = errors.New("the server is set up for another address")
)

// Problem sorts connection errors into things a person can fix.
type Problem int

const (
	ProblemOther       Problem = iota
	ProblemUnreachable         // nothing answered
	ProblemTimeout             // no answer in time
	ProblemLogin               // wrong email or password
	ProblemMFA                 // the account needs a two-factor code
	ProblemCertificate         // the TLS certificate isn't trusted
	ProblemPlainHTTP           // https was used, but the server only speaks http
	ProblemNotJoplin           // something else answered
	ProblemOrigin              // the server wants to be called by another address
)

// Diagnose reports what kind of problem err is.
func Diagnose(err error) Problem {
	var (
		api       *APIError
		cert      *tls.CertificateVerificationError
		authority x509.UnknownAuthorityError
		host      x509.HostnameError
		invalid   x509.CertificateInvalidError
		record    tls.RecordHeaderError
		netErr    net.Error
		dns       *net.DNSError
		op        *net.OpError
	)
	switch {
	case errors.Is(err, errOrigin):
		return ProblemOrigin
	case errors.Is(err, errNotJoplin):
		return ProblemNotJoplin
	case errors.As(err, &api):
		switch {
		case api.foreign:
			return ProblemNotJoplin
		case api.Code == "mfaCodeRequired":
			return ProblemMFA
		case api.Status == http.StatusForbidden && api.Code != "isReadOnly":
			return ProblemLogin
		}
	case errors.Is(err, http.ErrSchemeMismatch), errors.As(err, &record):
		return ProblemPlainHTTP
	case errors.As(err, &cert), errors.As(err, &authority), errors.As(err, &host), errors.As(err, &invalid):
		return ProblemCertificate
	case errors.Is(err, context.Canceled):
		return ProblemOther
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ProblemTimeout
	case errors.As(err, &dns), errors.As(err, &op):
		return ProblemUnreachable
	}
	return ProblemOther
}

// firstTry is how long https gets before http is tried, on a local network.
const firstTry = 8 * time.Second

// Find turns an address as someone typed or pasted it into the server's base
// URL. It asks the server who it is, without sending any credentials.
func Find(ctx context.Context, address string, opts Options) (string, error) {
	bases := candidates(address)
	if len(bases) == 0 {
		return "", errors.New("no server address given")
	}
	var first error
	for i, base := range bases {
		try, cancel := ctx, context.CancelFunc(func() {})
		if i+1 < len(bases) {
			try, cancel = context.WithTimeout(ctx, firstTry)
		}
		found, err := NewClient(base, "", "", opts).ping(try)
		cancel()
		if err == nil {
			return found, nil
		}
		if first == nil {
			first = err
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		switch Diagnose(err) {
		case ProblemUnreachable, ProblemTimeout, ProblemPlainHTTP:
		default:
			return "", err // it answered; never fall back past that
		}
	}
	return "", first
}

// candidates lists the base URLs an address may stand for. Without a scheme
// that is https, and on the local network then http: logging in sends the
// password, so elsewhere http has to be asked for.
func candidates(address string) []string {
	s := strings.TrimSpace(address)
	scheme := ""
	if i := strings.Index(s, "://"); i >= 0 {
		scheme, s = strings.ToLower(s[:i]), s[i+3:]
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimRight(s, "/")
	// Addresses copied from the browser end in a page of the web interface.
	for _, page := range []string{"/login", "/home", "/items", "/api"} {
		s = strings.TrimSuffix(s, page)
	}
	host, _, _ := strings.Cut(s, "/")
	switch {
	case host == "" || strings.ContainsAny(host, " @"):
		return nil
	case scheme == "http" || scheme == "https":
		return []string{scheme + "://" + s}
	case scheme != "":
		return nil
	case isLocal(host):
		return []string{"https://" + s, "http://" + s}
	}
	return []string{"https://" + s}
}

var tailscale = net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

// isLocal reports whether a host is on this computer or the local network.
func isLocal(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || tailscale.Contains(ip)
	}
	if !strings.Contains(host, ".") {
		return true
	}
	for _, suffix := range []string{".local", ".lan", ".home", ".internal", ".localhost", ".home.arpa"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// ping checks that a Joplin Server answers, and returns its base URL, which
// is another one if it redirects, say from http to https.
func (c *Client) ping(ctx context.Context) (string, error) {
	const path = "/api/ping"
	req, err := c.request(ctx, http.MethodGet, path[1:], "", nil, "")
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(string(data), "Invalid origin") {
		return "", errOrigin
	}
	var pong struct {
		Status string `json:"status"`
	}
	end := *resp.Request.URL
	base, ok := strings.CutSuffix(end.String(), path)
	if !ok || resp.StatusCode != http.StatusOK || json.Unmarshal(data, &pong) != nil || pong.Status != "ok" {
		return "", errNotJoplin
	}
	if req.URL.Scheme == "https" && end.Scheme != "https" {
		return "", errors.New("the server redirects from https to http, which would expose the password")
	}
	return base, nil
}
