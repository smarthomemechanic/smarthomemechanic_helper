package main

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestProxyRemovesWhatCloudflareAdds(t *testing.T) {
	var got *http.Request
	home := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r }))
	defer home.Close()
	target, _ := url.Parse(home.URL)
	proxy := httptest.NewServer(newProxy(target, newTransport()))
	defer proxy.Close()

	request, _ := http.NewRequest(http.MethodGet, proxy.URL+"/lovelace?x=1", nil)
	for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "Forwarded", "Cf-Connecting-Ip",
		"Cf-Access-Jwt-Assertion", "Cdn-Loop", "True-Client-Ip", "X-Real-Ip"} {
		request.Header.Set(name, "203.0.113.9")
	}
	request.Header.Set("Authorization", "Bearer kept")
	request.Header.Set("Cookie", "CF_Authorization=secret; kept=yes; CF_Binding=secret")
	if _, err := http.DefaultClient.Do(request); err != nil {
		t.Fatal(err)
	}
	for name := range got.Header {
		switch name {
		case "Authorization", "Cookie", "User-Agent", "Accept-Encoding":
		default:
			t.Errorf("%s reached Home Assistant", name)
		}
	}
	if cookie := got.Header.Get("Cookie"); cookie != "kept=yes" {
		t.Errorf("cookies: %q", cookie)
	}
	if got.Header.Get("Authorization") != "Bearer kept" || got.URL.String() != "/lovelace?x=1" || got.Host != target.Host {
		t.Errorf("request changed: %v %v %v", got.Header, got.URL, got.Host)
	}
}

func TestTransportRefusesAnotherCertificate(t *testing.T) {
	first := httptest.NewTLSServer(http.NotFoundHandler())
	defer first.Close()
	other := httptest.NewUnstartedServer(http.NotFoundHandler())
	other.TLS = &tls.Config{Certificates: []tls.Certificate{selfSigned(t)}}
	other.StartTLS()
	defer other.Close()

	client := &http.Client{Transport: newTransport()}
	if _, err := client.Get(first.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Get(other.URL); err == nil {
		t.Fatal("another certificate was accepted")
	}
}
