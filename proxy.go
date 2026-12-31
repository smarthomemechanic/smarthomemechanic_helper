package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// newTransport connects to Home Assistant. Home networks often use a
// certificate made out for another name, so the first certificate seen is
// remembered and any other one is refused for the rest of the session.
func newTransport() *http.Transport {
	var pinned []byte
	lock := make(chan struct{}, 1)
	return &http.Transport{
		MaxIdleConnsPerHost:   20,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 5 * time.Minute,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, // Replaced by the check below.
			VerifyConnection: func(state tls.ConnectionState) error {
				lock <- struct{}{}
				defer func() { <-lock }()
				leaf := state.PeerCertificates[0].Raw
				if pinned == nil {
					pinned = leaf
				}
				if !bytes.Equal(pinned, leaf) {
					return errors.New("Home Assistant's certificate changed during the session")
				}
				return nil
			},
		},
	}
}

// newProxy passes requests from the tunnel to Home Assistant.
//
// Home Assistant answers 400 to a request with X-Forwarded-For from a proxy it
// does not trust, so everything Cloudflare adds is removed. The Cloudflare
// login cookie is removed too: it is none of Home Assistant's business.
func newProxy(target *url.URL, transport http.RoundTripper) http.Handler {
	return &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(r *httputil.ProxyRequest) {
			// ReverseProxy has already dropped X-Forwarded-* and Forwarded here.
			r.SetURL(target)
			for name := range r.Out.Header {
				lower := strings.ToLower(name)
				if strings.HasPrefix(lower, "cf-") || lower == "cdn-loop" ||
					lower == "true-client-ip" || lower == "x-real-ip" {
					r.Out.Header.Del(name)
				}
			}
			cookies := r.In.Cookies()
			r.Out.Header.Del("Cookie")
			for _, cookie := range cookies {
				if !strings.HasPrefix(strings.ToUpper(cookie.Name), "CF_") {
					r.Out.AddCookie(cookie)
				}
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "Home Assistant does not answer. If it is restarting, wait a moment and reload.", http.StatusBadGateway)
		},
	}
}
