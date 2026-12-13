// Package egress is a local HTTP proxy that forwards only the hosts a sandbox
// policy names. Seatbelt cannot name an arbitrary domain, and a container
// cannot filter DNS itself; both point the process at this proxy and the
// proxy refuses everyone else.
package egress

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Proxy is one allowlisting egress proxy.
type Proxy struct {
	ln    net.Listener
	allow []rule
}

type rule struct {
	host string
	port string // empty matches any port
}

// Start listens on addr (for example "127.0.0.1:0") and forwards only allow.
// Entries are "host", "host:port", or "*.suffix".
func Start(addr string, allow []string) (*Proxy, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	p := &Proxy{ln: ln, allow: parseRules(allow)}
	go p.serve()
	return p, nil
}

// Close stops the listener. In-flight connections finish on their own.
func (p *Proxy) Close() error {
	if p == nil || p.ln == nil {
		return nil
	}
	return p.ln.Close()
}

// Port is the bound TCP port.
func (p *Proxy) Port() string {
	_, port, _ := net.SplitHostPort(p.ln.Addr().String())
	return port
}

// Env is the proxy environment for a process on this machine.
func (p *Proxy) Env() []string {
	return p.EnvFor(p.ln.Addr().String())
}

// EnvFor points HTTP clients at host (a host:port or a bare host). A bare
// host uses this proxy's port.
func (p *Proxy) EnvFor(host string) []string {
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(host, p.Port())
	}
	u := "http://" + host
	return []string{
		"http_proxy=" + u,
		"https_proxy=" + u,
		"HTTP_PROXY=" + u,
		"HTTPS_PROXY=" + u,
		"ALL_PROXY=" + u,
	}
}

func (p *Proxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		go p.handle(c)
	}
}

func (p *Proxy) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	host, port := requestHost(req)
	if !p.allowed(host, port) {
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	_ = c.SetDeadline(time.Time{})
	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(dialHost(host), port), 10*time.Second)
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	defer upstream.Close()
	if req.Method == http.MethodConnect {
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
		done := make(chan struct{}, 2)
		go func() { _, _ = io.Copy(upstream, br); done <- struct{}{} }()
		go func() { _, _ = io.Copy(c, upstream); done <- struct{}{} }()
		<-done
		return
	}
	req.Close = true
	if writeErr := req.Write(upstream); writeErr != nil {
		return
	}
	resp, err := http.ReadResponse(bufio.NewReader(upstream), req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	_ = resp.Write(c)
}

func (p *Proxy) allowed(host, port string) bool {
	for _, r := range p.allow {
		if !hostMatch(r.host, host) {
			continue
		}
		if r.port == "" || r.port == port {
			return true
		}
	}
	return false
}

func hostMatch(rule, host string) bool {
	rule = strings.ToLower(strings.Trim(rule, "[]"))
	host = strings.ToLower(strings.Trim(host, "[]"))
	if rule == host {
		return true
	}
	if (rule == "localhost" && (host == "127.0.0.1" || host == "::1")) ||
		((rule == "127.0.0.1" || rule == "::1") && host == "localhost") {
		return true
	}
	if strings.HasPrefix(rule, "*.") && (host == rule[2:] || strings.HasSuffix(host, rule[1:])) {
		return true
	}
	return false
}

// LoopbackOnly reports whether every entry is localhost, a loopback address,
// or a wildcard. Those are already expressible by Seatbelt; a domain is not.
func LoopbackOnly(allow []string) bool {
	if len(allow) == 0 {
		return false
	}
	for _, entry := range allow {
		if !loopbackEntry(entry) {
			return false
		}
	}
	return true
}

func loopbackEntry(entry string) bool {
	host := entry
	if h, _, err := net.SplitHostPort(entry); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" || host == "*" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func parseRules(allow []string) []rule {
	out := make([]rule, 0, len(allow))
	for _, entry := range allow {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if host, port, err := net.SplitHostPort(entry); err == nil {
			out = append(out, rule{host: host, port: port})
			continue
		}
		out = append(out, rule{host: entry})
	}
	return out
}

func requestHost(req *http.Request) (string, string) {
	if req.Method == http.MethodConnect {
		host, port, err := net.SplitHostPort(req.Host)
		if err != nil {
			return req.Host, "443"
		}
		return host, port
	}
	if req.URL != nil && req.URL.Host != "" {
		host, port, err := net.SplitHostPort(req.URL.Host)
		if err != nil {
			port = "80"
			if req.URL.Scheme == "https" {
				port = "443"
			}
			return req.URL.Host, port
		}
		return host, port
	}
	host, port, err := net.SplitHostPort(req.Host)
	if err != nil {
		return req.Host, "80"
	}
	return host, port
}

func dialHost(host string) string {
	if strings.EqualFold(host, "localhost") {
		return "127.0.0.1"
	}
	return host
}
