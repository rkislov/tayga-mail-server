package cluster

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
)

const (
	headerAccount     = "X-Tayga-Cluster-Account"
	headerNode        = "X-Tayga-Cluster-Node"
	headerIncarnation = "X-Tayga-Cluster-Incarnation"
	headerGeneration  = "X-Tayga-Cluster-Generation"
)

type routeContextKey struct{}

// RequestRoute is set only after the backend has checked peer identity and the
// current directory generation. Protocol/application adapters can reuse it.
func RequestRoute(ctx context.Context) (Route, bool) {
	r, ok := ctx.Value(routeContextKey{}).(Route)
	return r, ok
}

// AccountResolver MUST authenticate user-scoped keys and return a canonical
// identity, never a client-supplied routing header or unverified login string.
// Public requests may use fixed server-selected service keys; the application
// still performs its own authentication and authorization.
type AccountResolver func(*http.Request) (string, error)

// SetRouteHeaders is used only by authenticated frontend transports. Backends
// still verify mutual TLS and the complete assignment before trusting them.
func SetRouteHeaders(h http.Header, route Route) {
	clearRouteHeaders(h)
	h.Set(headerAccount, route.Account)
	h.Set(headerNode, route.NodeID)
	h.Set(headerIncarnation, route.Incarnation)
	h.Set(headerGeneration, strconv.FormatInt(route.Generation, 10))
}

// HTTPFrontend proxies a request exactly once. In particular, it never retries a
// mutation on a new owner after a transport error with an unknown outcome.
type HTTPFrontend struct {
	Directory *Directory
	Account   AccountResolver
	Meeting   MeetingResolver
	TLS       *tls.Config
}

func clearRouteHeaders(h http.Header) {
	for _, name := range []string{headerAccount, headerNode, headerIncarnation, headerGeneration, clientAddressHeader} {
		h.Del(name)
	}
}

func (f *HTTPFrontend) Handler() (http.Handler, error) {
	if f.Directory == nil || f.Account == nil || f.TLS == nil || f.TLS.InsecureSkipVerify || len(f.TLS.Certificates) == 0 {
		return nil, errors.New("cluster: directory, authenticated account resolver and verified mutual TLS required")
	}
	tlsConfig := f.TLS.Clone()
	if tlsConfig.MinVersion < tls.VersionTLS12 {
		tlsConfig.MinVersion = tls.VersionTLS12
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect || strings.HasPrefix(r.URL.Path, "/__cluster/") {
			http.Error(w, "private cluster endpoint", http.StatusForbidden)
			return
		}
		account, meeting, err := resolveTarget(r, f.Account, f.Meeting)
		if err != nil {
			writeRouteError(w, err)
			return
		}
		var route Route
		if meeting != nil {
			route, err = f.Directory.ResolveMeeting(r.Context(), *meeting)
		} else if account == AuthIngressAccount {
			if !AuthIngressRequest(r) {
				http.Error(w, "authentication transport required", http.StatusForbidden)
				return
			}
			route, err = f.Directory.AuthIngress(r.Context())
		} else {
			route, err = f.Directory.Resolve(r.Context(), account)
		}
		if err != nil {
			writeRouteError(w, err)
			return
		}
		target, err := url.Parse(route.URL)
		if err != nil {
			http.Error(w, "backend unavailable", http.StatusServiceUnavailable)
			return
		}
		proxy := &httputil.ReverseProxy{
			Transport:     transport,
			FlushInterval: -1, // SSE/streaming responses must not wait for a buffer.
			Rewrite: func(p *httputil.ProxyRequest) {
				p.SetURL(target)
				p.Out.Host = p.In.Host
				SetRouteHeaders(p.Out.Header, route)
				p.Out.Header.Set(clientAddressHeader, p.In.RemoteAddr)
				p.SetXForwarded()
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				http.Error(w, "backend connection failed; operation outcome may be unknown", http.StatusBadGateway)
			},
		}
		proxy.ServeHTTP(w, r)
	}), nil
}

// HTTPBackend verifies the mTLS frontend, the authenticated application account
// and the assignment before handing a request to the application. It must not
// be used as a substitute for fencing in-flight work or guarding background jobs.
type HTTPBackend struct {
	Directory *Directory
	Node      Node
	Frontends map[string]bool // verified certificate CommonNames, pinned by the operator
	Account   AccountResolver
	Meeting   MeetingResolver
	inFlight  meetingRequests
	// AllowMailIngress permits only the restricted native ingress transport.
	// It never grants mailbox ownership or HTTP application access.
	AllowMailIngress bool
	AllowAuthIngress bool
}

func (b *HTTPBackend) Handler(next http.Handler) (http.Handler, error) {
	if b.Directory == nil || b.Account == nil || next == nil || len(b.Frontends) == 0 || validateNode(b.Node) != nil {
		return nil, errors.New("cluster: directory, node, trusted frontends, account resolver and handler required")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 || !b.Frontends[r.TLS.VerifiedChains[0][0].Subject.CommonName] {
			http.Error(w, "verified frontend certificate required", http.StatusForbidden)
			return
		}
		generation, err := strconv.ParseInt(r.Header.Get(headerGeneration), 10, 64)
		if err != nil || generation < 1 {
			http.Error(w, "invalid cluster route", http.StatusBadRequest)
			return
		}
		route := Route{Account: r.Header.Get(headerAccount), NodeID: r.Header.Get(headerNode), Incarnation: r.Header.Get(headerIncarnation), Generation: generation}
		if route.NodeID != b.Node.ID || route.Incarnation != b.Node.Incarnation {
			http.Error(w, "wrong backend incarnation", http.StatusConflict)
			return
		}
		account, meeting, err := resolveTarget(r, b.Account, b.Meeting)
		if err != nil || account == "" || route.Account != account {
			http.Error(w, "account does not match route", http.StatusForbidden)
			return
		}
		if meeting != nil {
			if !b.inFlight.start(account) {
				http.Error(w, "room closing", http.StatusServiceUnavailable)
				return
			}
			defer b.inFlight.finish(account)
			err = b.Directory.CheckMeeting(r.Context(), *meeting, route)
		} else if route.Account == AuthIngressAccount {
			if !b.AllowAuthIngress || !AuthIngressRequest(r) {
				http.Error(w, "authentication transport required", http.StatusForbidden)
				return
			}
			err = b.Directory.CheckAuthIngress(r.Context(), route)
		} else if route.Account == MailIngressAccount {
			if !b.AllowMailIngress || !MailIngressRequest(r) {
				http.Error(w, "mail ingress transport required", http.StatusForbidden)
				return
			}
			err = b.Directory.CheckIngress(r.Context(), route)
		} else {
			err = b.Directory.Check(r.Context(), route)
		}
		if err != nil {
			http.Error(w, "stale or unavailable cluster route", http.StatusServiceUnavailable)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), routeContextKey{}, route))
		if address := r.Header.Get(clientAddressHeader); address != "" {
			host, port, err := net.SplitHostPort(address)
			if err != nil || net.ParseIP(host) == nil || port == "" {
				http.Error(w, "invalid client address", 400)
				return
			}
			r.RemoteAddr = address
		}
		next.ServeHTTP(w, r)
	}), nil
}
