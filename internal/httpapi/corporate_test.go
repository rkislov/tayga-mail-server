package httpapi

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewjam/saml"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/testutil/ldapfixture"
)

type testSAMLSP struct{ metadata *saml.EntityDescriptor }

func (s testSAMLSP) GetServiceProvider(r *http.Request, id string) (*saml.EntityDescriptor, error) {
	return s.metadata, nil
}

func TestCorporateSAML(t *testing.T) {
	st := ldapfixture.SQLite(t)
	user := ldapfixture.Seed(t, st, "alice", "ldap")
	directory := ldapfixture.New(t)
	cfg := directory.Config()
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(17), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	der, e := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if e != nil {
		t.Fatal(e)
	}
	cert, e := x509.ParseCertificate(der)
	if e != nil {
		t.Fatal(e)
	}
	idp := &saml.IdentityProvider{Key: key, Certificate: cert, MetadataURL: url.URL{Scheme: "https", Host: "idp.corp.test", Path: "/metadata"}, SSOURL: url.URL{Scheme: "https", Host: "idp.corp.test", Path: "/sso"}}
	raw, e := xml.Marshal(idp.Metadata())
	if e != nil {
		t.Fatal(e)
	}
	p := cfg.Corporate[ldapfixture.Domain]
	p.SAMLMetadata = filepath.Join(t.TempDir(), "idp.xml")
	if e = os.WriteFile(p.SAMLMetadata, raw, 0600); e != nil {
		t.Fatal(e)
	}
	cfg.Corporate[ldapfixture.Domain] = p
	handler := func() http.Handler {
		l := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
		l.Corporate = cfg.Corporate
		return (&Server{cfg: cfg, authn: l, store: st}).AuthenticationHandler()
	}
	a, b := handler(), handler()
	const prefix = corporatePath + ldapfixture.Domain + "/"
	call := func(h http.Handler, method, path string, body url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, cfg.HTTP.PublicURL+path, strings.NewReader(body.Encode()))
		if body != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else if method == "POST" {
			r.Header.Set("X-Tayga-SSO", "1")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	challenge := call(a, "POST", prefix+"kerberos", nil, nil)
	if challenge.Code != 401 || challenge.Header().Get("WWW-Authenticate") != "Negotiate" {
		t.Fatal("missing challenge", challenge.Code)
	}
	if w := call(a, "POST", prefix+"start", url.Values{}, nil); w.Code != 401 {
		t.Fatal("start without header")
	}
	w := call(a, "GET", prefix+"metadata", nil, nil)
	var metadata saml.EntityDescriptor
	if w.Code != 200 || xml.Unmarshal(w.Body.Bytes(), &metadata) != nil || metadata.EntityID != cfg.HTTP.PublicURL+prefix+"metadata" {
		t.Fatalf("metadata %d", w.Code)
	}
	idp.ServiceProviderProvider = testSAMLSP{&metadata}
	cookie := func(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
		t.Helper()
		for _, c := range w.Result().Cookies() {
			if c.Name == name && c.Secure && c.HttpOnly && c.MaxAge > 0 && c.Path == "/" {
				return c
			}
		}
		t.Fatal("missing secure cookie", name)
		return nil
	}
	for _, test := range []string{"valid", "tampered", "audience", "request", "foreign", "blocked"} {
		t.Run(test, func(t *testing.T) {
			start := call(a, "POST", prefix+"start", nil, nil)
			var next struct{ Location string }
			if start.Code != 200 || json.Unmarshal(start.Body.Bytes(), &next) != nil {
				t.Fatalf("start %d", start.Code)
			}
			browser := cookie(t, start, samlBrowser)
			req, e := saml.NewIdpAuthnRequest(idp, httptest.NewRequest("GET", next.Location, nil))
			if e != nil {
				t.Fatal(e)
			}
			if e = req.Validate(); e != nil {
				t.Fatal(e)
			}
			if test == "request" {
				req.Request.ID = "unrelated"
			}
			email := user.Email
			if test == "foreign" {
				email = "alice@other.test"
			}
			e = saml.DefaultAssertionMaker{}.MakeAssertion(req, &saml.Session{ID: "test", CreateTime: time.Now().UTC(), ExpireTime: time.Now().Add(time.Hour), UserName: "alice", NameID: email, UserEmail: email})
			if e != nil {
				t.Fatal(e)
			}
			if test == "audience" {
				req.Assertion.Conditions.AudienceRestrictions[0].Audience.Value = "https://other.test/sp"
			}
			form, e := req.PostBinding()
			if e != nil {
				t.Fatal(e)
			}
			if test == "tampered" {
				xmlBytes, _ := base64.StdEncoding.DecodeString(form.SAMLResponse)
				form.SAMLResponse = base64.StdEncoding.EncodeToString(bytes.ReplaceAll(xmlBytes, []byte(email), []byte("bob@corp.test")))
			}
			body := url.Values{"RelayState": {form.RelayState}, "SAMLResponse": {form.SAMLResponse}}
			if w := call(b, "POST", prefix+"acs", body, nil); w.Code != 401 {
				t.Fatal("accepted without browser")
			}
			acs := call(b, "POST", prefix+"acs", body, browser)
			if test != "valid" && test != "blocked" {
				if acs.Code != 401 {
					t.Fatal("accepted invalid assertion", acs.Code)
				}
				return
			}
			if acs.Code != 303 || acs.Header().Get("Location") != "/#corporate" {
				t.Fatal("ACS", acs.Code)
			}
			ticket := cookie(t, acs, samlTicket)
			if replay := call(a, "POST", prefix+"acs", body, browser); replay.Code != 401 {
				t.Fatal("ACS replay")
			}
			directory.Disabled.Store(test == "blocked")
			login := call(a, "POST", corporatePath+"exchange", nil, ticket)
			if test == "blocked" {
				if login.Code != 401 {
					t.Fatal("directory block")
				}
				return
			}
			var result auth.LoginResult
			if login.Code != 200 || json.Unmarshal(login.Body.Bytes(), &result) != nil || result.Tokens == nil || result.UserEmail != email {
				t.Fatal("exchange", login.Code)
			}
			if replay := call(b, "POST", corporatePath+"exchange", nil, ticket); replay.Code != 401 {
				t.Fatal("ticket replay")
			}
		})
	}
}
