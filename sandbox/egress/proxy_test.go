package egress_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/sandbox/egress"
)

func TestProxyAllowsOnlyNamedHosts(t *testing.T) {
	allowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "yes")
	}))
	defer allowed.Close()
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "no")
	}))
	defer blocked.Close()

	allowURL, _ := url.Parse(allowed.URL)
	proxy, err := egress.Start("127.0.0.1:0", []string{"localhost:" + allowURL.Port(), "*.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	raw := proxy.Env()[0]
	proxyURL, err := url.Parse(strings.TrimPrefix(raw, "http_proxy="))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	res, err := client.Get(allowed.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "yes" {
		t.Fatalf("allowed = %d %q", res.StatusCode, body)
	}

	res, err = client.Get(blocked.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("blocked status = %d", res.StatusCode)
	}
}
